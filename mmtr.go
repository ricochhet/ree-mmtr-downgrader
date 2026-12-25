package main

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
)

// Defaults for the GUI material family this was derived from. A v4 reference
// file given with -ref replaces them.
const (
	defaultRecordsEnd = 327504
	defaultV5Strings  = 409376
	defaultBlobRefs   = 3565
)

type profile struct{ recordsEnd, blobRefs int }

func check(d []byte, version uint16) error {
	if len(d) < 0x118 || string(d[:4]) != "SDF\x00" {
		return errors.New("not a mmtr file")
	}

	if v := le.Uint16(d[4:]); v != version {
		return fmt.Errorf("format is v%d, expected v%d", v, version)
	}

	return nil
}

func countRefs(d []byte, shaders []blob) (n int) {
	offs := map[uint64]bool{}
	for _, s := range shaders {
		offs[uint64(s.off)] = true
	}

	for i := 0; i+8 <= shaders[0].off; i += 8 {
		if offs[le.Uint64(d[i:])] {
			n++
		}
	}

	return n
}

func refProfile(ref []byte) (profile, error) {
	if err := check(ref, 4); err != nil {
		return profile{}, fmt.Errorf("reference: %w", err)
	}

	s := findShaders(ref)
	if len(s) == 0 {
		return profile{}, errors.New("reference has no shaders")
	}

	return profile{int(le.Uint64(ref[0x50:])), countRefs(ref, s)}, nil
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

	for r := 0; r+32 <= len(head); r += 8 {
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

// convert turns a v5 mmtr into v4. progress is called after each shader.
func convert(d *dxc, src []byte, p *profile, progress func(done, total int)) ([]byte, int, error) {
	if err := check(src, 5); err != nil {
		return nil, 0, err
	}

	out := append([]byte(nil), src...)

	end := int(le.Uint64(out[0x50:]))
	if p == nil {
		if end != defaultV5Strings {
			return nil, 0, fmt.Errorf(
				"unknown material family (strings at %d): pass a v4 original with -ref",
				end,
			)
		}

		p = &profile{defaultRecordsEnd, defaultBlobRefs}
	}

	start := p.recordsEnd

	shaders := findShaders(out)
	if len(shaders) == 0 || start < 0x118 || start >= end || end > shaders[0].off ||
		(end-start)%8 != 0 {
		return nil, 0, fmt.Errorf(
			"file layout does not match (records end %d, strings %d)",
			start,
			end,
		)
	}

	for _, s := range shaders {
		t := s.off + s.size
		if t+8 > len(out) || le.Uint64(out[t:]) != trailerHash(out[s.off:t]) {
			return nil, 0, fmt.Errorf("shader at %d has an unexpected hash", s.off)
		}
	}

	for i := 8; i+8 <= start; i += 8 {
		if v := le.Uint64(out[i:]); v > uint64(start) && v < uint64(end) {
			return nil, 0, fmt.Errorf(
				"record at %d points into the v5 block; use -ref with a matching v4 file",
				i,
			)
		}
	}

	l, err := fixReflection(out[:shaders[0].off])
	if err != nil {
		return nil, 0, err
	}

	changed := 0

	for n, s := range shaders {
		c, err := convertShader(d, out[s.off:s.off+s.size], l)
		if err != nil {
			return nil, 0, fmt.Errorf("shader %d: %w", n, err)
		}

		if c != nil {
			copy(out[s.off:], c)
			le.PutUint64(out[s.off+s.size:], trailerHash(c))

			changed++
		}

		progress(n+1, len(shaders))
	}

	relocate := func(from, to int) {
		for i := from; i+8 <= to; i += 8 {
			if v := le.Uint64(out[i:]); v >= uint64(end) && v <= uint64(len(out)) {
				le.PutUint64(out[i:], v-uint64(end-start))
			}
		}
	}
	first := shaders[0].off

	relocate(8, start)
	relocate(end, first)
	out = append(out[:start], out[end:]...)
	le.PutUint16(out[4:], 4)

	if got := countRefs(out, findShaders(out)); got != p.blobRefs {
		return nil, 0, fmt.Errorf(
			"converted file has %d shader references, expected %d; use -ref with a matching v4 file",
			got,
			p.blobRefs,
		)
	}

	return out, changed, nil
}
