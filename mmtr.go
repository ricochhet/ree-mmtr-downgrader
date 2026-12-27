package main

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// A mmtr is a 16 byte header, one set of records per platform (four in v4, five
// in v5), data the sets share, then strings and shaders. A set is as many 272
// byte records as the header says at offset 6. v5 mesh materials also have a
// block of zeros after the sets, which v4 omits.
const (
	headerSize = 16
	recordSize = 272
	v4Sets     = 4
	v5Sets     = 5
)

// profile is what a v4 reference tells us about a material.
type profile struct{ setSize int }

var errNotV4 = errors.New("not a v4 mmtr")

func check(d []byte, version uint16) error {
	if len(d) < 0x118 || string(d[:4]) != "SDF\x00" {
		return errors.New("not a mmtr file")
	}

	if v := le.Uint16(d[4:]); v != version {
		return fmt.Errorf("format is v%d, expected v%d", v, version)
	}

	return nil
}

type records struct {
	shaders []blob
	refs    map[int]int // position of each shader pointer, to shader index
	strings int         // start of the string and reflection data
	set     int         // size of one set
	end     int         // end of the sets
	zeros   int         // length of the block of zeros after the sets
}

// stringsStart is the lowest section pointer in the header area.
func stringsStart(d []byte, first int) int {
	low := 0

	for i := 0x50; i < 0xa0; i += 8 {
		if v := le.Uint64(d[i:]); v > 0x118 && v <= uint64(first) && (low == 0 || int(v) < low) {
			low = int(v)
		}
	}

	return low
}

// parse finds the sets of a mmtr, from the file alone.
func parse(d []byte, sets int) (records, error) {
	var r records

	r.shaders = findShaders(d)
	if len(r.shaders) == 0 {
		return r, errors.New("no shaders found")
	}

	first := r.shaders[0].off

	r.strings = stringsStart(d, first)
	if r.strings == 0 {
		return r, errors.New("cannot find the string table")
	}

	r.set = int(le.Uint16(d[6:])) * recordSize

	r.end = headerSize + sets*r.set
	if r.set == 0 || r.end > r.strings {
		return r, fmt.Errorf("%d sets of %d bytes do not fit before the strings", sets, r.set)
	}

	index := map[uint64]int{}
	for n, s := range r.shaders {
		index[uint64(s.off)] = n
	}

	r.refs = map[int]int{}
	shared := r.strings

	for i := headerSize; i+8 <= r.strings; i += 8 {
		v := le.Uint64(d[i:])
		if n, ok := index[v]; ok {
			r.refs[i] = n
		}

		// The first thing pointed at after the sets is where shared data starts.
		if v%8 == 0 && v >= uint64(r.end) && v < uint64(shared) {
			shared = int(v)
		}
	}

	gap := shared - r.end
	if sets == v5Sets && gap > 0 {
		if gap%(sets*recordSize) != 0 || len(bytes.Trim(d[r.end:shared], "\x00")) != 0 {
			return r, fmt.Errorf("unknown data after the record sets (%d bytes)", gap)
		}

		r.zeros = gap
	}

	return r, nil
}

func refProfile(ref []byte) (profile, error) {
	if err := check(ref, 4); err != nil {
		return profile{}, fmt.Errorf("reference: %w: %w", errNotV4, err)
	}

	r, err := parse(ref, v4Sets)
	if err != nil {
		return profile{}, fmt.Errorf("reference: %w", err)
	}

	return profile{r.set}, nil
}

type field struct {
	name   string
	offset int
}

type cbuffer struct {
	record, size, count, table int
	fields                     []field
}

func cstring(d []byte, i int) string {
	if i < 0 || i >= len(d) {
		return ""
	}

	n := bytes.IndexByte(d[i:], 0)
	if n < 0 {
		return ""
	}

	return string(d[i : i+n])
}

// reflection finds every record in the mmtr that describes the named cbuffer.
func reflection(head []byte, name string) (out []cbuffer) {
	at := bytes.Index(head, []byte("\x00"+name+"\x00")) + 1
	if at == 0 {
		return out
	}

	// Records after the strings are only 4 byte aligned in some materials.
	for r := 0; r+32 <= len(head); r += 4 {
		if le.Uint64(head[r:]) != uint64(at) {
			continue
		}

		c := cbuffer{
			record: r,
			size:   int(le.Uint32(head[r+16:])),
			count:  int(le.Uint32(head[r+20:])),
			table:  int(le.Uint32(head[r+24:])),
		}
		if c.count <= 0 || c.count > 4096 || c.table <= 0 || c.table+16*c.count > len(head) {
			continue
		}

		for k := range c.count {
			e := head[c.table+16*k:]
			c.fields = append(
				c.fields,
				field{cstring(head, int(le.Uint64(e))), int(le.Uint16(e[12:]))},
			)
		}

		out = append(out, c)
	}

	return out
}

// fixReflection drops the v5-only fields from the mmtr's EnvironmentInfo table.
func fixReflection(head []byte) (layout, error) {
	recs := reflection(head, "EnvironmentInfo")
	if len(recs) == 0 {
		return layout{}, errors.New("no EnvironmentInfo table found")
	}

	first := recs[0]
	l := layout{oldSize: first.size}

	var keep []int

	for k, f := range first.fields {
		if !strings.HasSuffix(f.name, "DummyHandle") {
			keep = append(keep, k)
			continue
		}

		if l.length == 0 {
			l.start = f.offset
		}

		if f.offset != l.start+l.length {
			return l, errors.New("v5-only fields are not contiguous")
		}

		l.length += 4
	}

	if l.length == 0 || l.length%16 != 0 {
		return l, fmt.Errorf("unexpected EnvironmentInfo layout (%d bytes of v5 fields)", l.length)
	}

	var table []byte
	for _, k := range keep {
		e := append([]byte(nil), head[first.table+16*k:first.table+16*k+16]...)
		if off := int(le.Uint16(e[12:])); off > l.start {
			le.PutUint16(e[12:], uint16(off-l.length))
		}

		table = append(table, e...)
	}

	for _, r := range recs {
		if r.table != first.table || r.size != first.size {
			return l, errors.New("EnvironmentInfo records disagree")
		}

		le.PutUint32(head[r.record+16:], uint32(l.oldSize-l.length))
		le.PutUint32(head[r.record+20:], uint32(len(keep)))
	}

	old := head[first.table : first.table+16*first.count]
	clear(old[copy(old, table):])

	return l, nil
}

// span is a range of bytes that v4 does not have.
type span struct{ from, to int }

type conversion struct {
	records

	cuts []span
	keep int // number of shaders still used
}

// shift returns where an offset of the v5 file lands once the cuts are made.
func (c conversion) shift(v int) int {
	out := v

	for _, s := range c.cuts {
		if v >= s.to {
			out -= s.to - s.from
		}
	}

	return out
}

func (c conversion) removed(v int) bool {
	return slices.ContainsFunc(c.cuts, func(s span) bool { return v >= s.from && v < s.to })
}

// cuts picks the bytes to remove: the fifth set and the block of zeros.
func cuts(r records) []span {
	out := []span{{headerSize + v4Sets*r.set, r.end}}
	if r.zeros > 0 {
		out = append(out, span{r.end, r.end + r.zeros})
	}

	return out
}

// plan checks, without changing anything, that a v5 mmtr can be converted. The
// profile of a v4 reference, if given, must agree with the file.
func plan(src []byte, p *profile) (conversion, error) {
	var c conversion

	if err := check(src, 5); err != nil {
		return c, err
	}

	r, err := parse(src, v5Sets)
	if err != nil {
		return c, err
	}

	if p != nil && p.setSize != r.set {
		return c, fmt.Errorf("sets are %d bytes, but %d in the reference", r.set, p.setSize)
	}

	c.records, c.cuts = r, cuts(r)

	// Modded files often carry stale hashes, so only require room for them.
	last := r.shaders[len(r.shaders)-1]
	if last.off+last.size+8 > len(src) {
		return c, errors.New("file is truncated")
	}

	for pos, n := range r.refs {
		if !c.removed(pos) {
			c.keep = max(c.keep, n+1)
		}
	}

	for i := headerSize; i+8 <= r.strings; i += 8 {
		v := le.Uint64(src[i:])
		if !c.removed(i) && v%8 == 0 && v < uint64(len(src)) && c.removed(int(v)) {
			return c, fmt.Errorf("record at %d points into data that v4 does not have", i)
		}
	}

	if len(reflection(src[:r.shaders[0].off], "EnvironmentInfo")) == 0 {
		return c, errors.New("no EnvironmentInfo table found")
	}

	return c, nil
}

// apply moves the pointers, removes the cut ranges and unused shaders, and sets
// the version.
func (c conversion) apply(out []byte) []byte {
	first := c.shaders[0].off
	low := uint64(c.cuts[0].from)
	starts := map[uint64]bool{}

	for _, b := range c.shaders {
		starts[uint64(b.off)] = true
	}

	move := func(i int) bool {
		v := le.Uint64(out[i:])
		// Pointers lead to tables, strings or the start of a shader. Anything
		// else is an ordinary number that only looks like an offset.
		if v < low || (v > uint64(first) && !starts[v]) {
			return false
		}

		le.PutUint64(out[i:], uint64(c.shift(int(v))))

		return true
	}

	// Set records are 8 byte aligned. Data after the strings is only 4 byte
	// aligned in some materials; a pointer read 4 bytes early is out of range.
	for i := 8; i+8 <= c.strings; i += 8 {
		move(i)
	}

	for i := c.strings; i+8 <= first; i += 4 {
		if move(i) {
			i += 4
		}
	}

	last := c.shaders[c.keep-1]
	out = out[:last.off+last.size+8]

	for _, s := range slices.Backward(c.cuts) {
		out = slices.Delete(out, s.from, s.to)
	}

	le.PutUint16(out[4:], 4)

	return out
}

// convert turns a v5 mmtr into v4. progress is called after each shader.
func convert(d *dxc, src []byte, p *profile, progress func(done, total int)) ([]byte, int, error) {
	out := slices.Clone(src)

	c, err := plan(out, p)
	if err != nil {
		return nil, 0, err
	}

	l, err := fixReflection(out[:c.shaders[0].off])
	if err != nil {
		return nil, 0, err
	}

	changed := 0

	for n, s := range c.shaders[:c.keep] {
		patched, err := convertShader(d, out[s.off:s.off+s.size], l)
		if err != nil {
			return nil, 0, fmt.Errorf("shader %d: %w", n, err)
		}

		if patched != nil {
			copy(out[s.off:], patched)

			changed++
		}

		// Written for unchanged shaders too, which repairs stale hashes.
		end := s.off + s.size
		le.PutUint64(out[end:], trailerHash(out[s.off:end]))

		progress(n+1, c.keep)
	}

	out = c.apply(out)

	if _, err := parse(out, v4Sets); err != nil {
		return nil, 0, fmt.Errorf("converted file does not read back: %w", err)
	}

	return out, changed, nil
}
