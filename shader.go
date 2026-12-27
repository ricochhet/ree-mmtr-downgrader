package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

type blob struct{ off, size int }

type part struct {
	tag  string
	data []byte
}

func findShaders(d []byte) (out []blob) {
	for i := 0; ; {
		j := bytes.Index(d[i:], []byte("DXBC"))
		if j < 0 {
			return out
		}

		i += j
		if i+32 <= len(d) && le.Uint32(d[i+20:]) == 1 {
			size, n := int(le.Uint32(d[i+24:])), le.Uint32(d[i+28:])
			if n > 0 && n < 64 && size > 32 && i+size <= len(d) {
				out = append(out, blob{i, size})
				i += size

				continue
			}
		}

		i += 4
	}
}

func parts(c []byte) (out []part) {
	for k := range le.Uint32(c[28:]) {
		q := int(le.Uint32(c[32+4*k:]))
		n := int(le.Uint32(c[q+4:]))
		out = append(out, part{string(c[q : q+4]), c[q+8 : q+8+n]})
	}

	return out
}

func build(ps []part) []byte {
	head := 32 + 4*len(ps)

	bodyLen := 0
	for _, p := range ps {
		bodyLen += 8 + len(p.data)
	}

	out := make([]byte, head+bodyLen)
	copy(out, "DXBC")

	pos := head
	for k, p := range ps {
		le.PutUint32(out[32+4*k:], uint32(pos))
		copy(out[pos:], p.tag)
		pos += len(p.tag)
		le.PutUint32(out[pos:], uint32(len(p.data)))
		pos += 4
		copy(out[pos:], p.data)
		pos += len(p.data)
	}

	le.PutUint32(out[20:], 1)
	le.PutUint32(out[24:], uint32(len(out)))
	le.PutUint32(out[28:], uint32(len(ps)))
	h := containerHash(out)
	copy(out[4:20], h[:])

	return out
}

// layout describes the fields removed from EnvironmentInfo, in bytes.
type layout struct{ start, length, oldSize int }

var (
	envBinding = regexp.MustCompile(
		`(?m)^; EnvironmentInfo +cbuffer +\S+ +\S+ +CB(\d+) +cb(\d+)(?:,space(\d+))? `,
	)
	funcRe   = regexp.MustCompile(`(?s)\ndefine .*?\n}\n`)
	createRe = regexp.MustCompile(
		`(%[\w.]+) = call %dx\.types\.Handle @dx\.op\.createHandle\(i32 57, i8 2, i32 (\d+),`,
	)
	bindRe = regexp.MustCompile(
		`(%[\w.]+) = call %dx\.types\.Handle @dx\.op\.createHandleFromBinding\(i32 217, %dx\.types\.ResBind \{ i32 (\d+), i32 \d+, i32 (\d+), i8 2 \}`,
	)
	srvHandleRe = regexp.MustCompile(
		`(%[\w.]+) = call %dx\.types\.Handle @dx\.op\.createHandle\(i32 57, i8 0, i32 (\d+),`,
	)
	srvBindRe = regexp.MustCompile(
		`(%[\w.]+) = call %dx\.types\.Handle @dx\.op\.createHandleFromBinding\(i32 217, ` +
			`%dx\.types\.ResBind (?:\{ i32 (\d+), i32 \d+, i32 (\d+), i8 0 \}|zeroinitializer)`)
	annotateRe = regexp.MustCompile(
		`(%[\w.]+) = call %dx\.types\.Handle @dx\.op\.annotateHandle\(i32 216, %dx\.types\.Handle (%[\w.]+),`,
	)
	loadRe = regexp.MustCompile(
		`( +)(%[\w.]+)( = call %dx\.types\.CBufRet\.\w+ @dx\.op\.cbufferLoadLegacy\.\w+\(i32 59, %dx\.types\.Handle )(%[\w.]+), i32 (%?[\w.]+)\)`,
	)
)

// v5 shaders guard a material's bindless data by comparing a value in
// BindlessBuffer with an ID of that material. A v4 game does not write it.
var (
	bindlessBinding = regexp.MustCompile(
		`(?m)^; BindlessBuffer +texture +\S+ +\S+ +T(\d+) +t(\d+)(?:,space(\d+))? `,
	)
	rawLoadRe = regexp.MustCompile(
		`(%[\w.]+) = call %dx\.types\.ResRet\.i32 @dx\.op\.rawBufferLoad\.i32\(i32 139, %dx\.types\.Handle (%[\w.]+),`,
	)
	firstRe = regexp.MustCompile(
		`(%[\w.]+) = extractvalue %dx\.types\.ResRet\.i32 (%[\w.]+), 0\b`,
	)
	compareRe = regexp.MustCompile(`(= icmp (?:eq|ne) i32 )(%[\w.]+), (\d+)\b`)
)

// smallestMarker keeps ordinary flag values, such as 1, from being taken for IDs.
const smallestMarker = 256

// bindlessHandles lists the handles of one function that refer to BindlessBuffer.
func bindlessHandles(fn, rangeID, register, space string) map[string]bool {
	handles, raw := map[string]bool{}, map[string]bool{}

	for _, h := range srvHandleRe.FindAllStringSubmatch(fn, -1) {
		handles[h[1]] = h[2] == rangeID
	}

	for _, h := range srvBindRe.FindAllStringSubmatch(fn, -1) {
		// An all zero binding is printed as zeroinitializer: register 0, space 0.
		reg, sp := cmp.Or(h[2], "0"), cmp.Or(h[3], "0")
		raw[h[1]] = reg == register && sp == space
	}

	for _, h := range annotateRe.FindAllStringSubmatch(fn, -1) {
		handles[h[1]] = handles[h[1]] || raw[h[2]]
	}

	return handles
}

// unmark makes every marker check behave as if the marker were present.
func unmark(ll string) string {
	m := bindlessBinding.FindStringSubmatch(ll)
	if m == nil {
		return ll
	}

	space := m[3]
	if space == "" {
		space = "0"
	}

	return funcRe.ReplaceAllStringFunc(ll, func(fn string) string {
		handles := bindlessHandles(fn, m[1], m[2], space)
		loads, values := map[string]bool{}, map[string]bool{}

		for _, l := range rawLoadRe.FindAllStringSubmatch(fn, -1) {
			loads[l[1]] = handles[l[2]]
		}

		for _, v := range firstRe.FindAllStringSubmatch(fn, -1) {
			values[v[1]] = loads[v[2]]
		}

		return compareRe.ReplaceAllStringFunc(fn, func(s string) string {
			c := compareRe.FindStringSubmatch(s)
			if id, err := strconv.Atoi(c[3]); err != nil || id < smallestMarker || !values[c[2]] {
				return s
			}

			// Comparing the value with itself is what a matching marker gives.
			return c[1] + c[2] + ", " + c[2]
		})
	})
}

// rewrite adapts disassembled DXIL to v4. It returns "" if nothing changes.
func rewrite(ll string, l layout) (string, error) {
	unmarked := unmark(ll)

	moved, err := moveEnvironment(unmarked, l)
	switch {
	case err != nil:
		return "", err
	case moved != "":
		return moved, nil
	case unmarked != ll:
		return unmarked, nil
	default:
		return "", nil
	}
}

// moveEnvironment moves EnvironmentInfo reads in disassembled DXIL to the v4
// layout.
// It returns "" if the shader does not bind EnvironmentInfo.
func moveEnvironment(ll string, l layout) (string, error) {
	m := envBinding.FindStringSubmatch(ll)
	if m == nil {
		return "", nil
	}

	rid, reg, space := m[1], m[2], m[3]
	if space == "" {
		space = "0"
	}

	var failure error

	dyn := 0
	ll = funcRe.ReplaceAllStringFunc(ll, func(fn string) string {
		handles, raw := map[string]bool{}, map[string]bool{}
		for _, h := range createRe.FindAllStringSubmatch(fn, -1) {
			handles[h[1]] = handles[h[1]] || h[2] == rid
		}

		for _, h := range bindRe.FindAllStringSubmatch(fn, -1) {
			raw[h[1]] = h[2] == reg && h[3] == space
		}

		for _, h := range annotateRe.FindAllStringSubmatch(fn, -1) {
			handles[h[1]] = handles[h[1]] || raw[h[2]]
		}

		return loadRe.ReplaceAllStringFunc(fn, func(s string) string {
			g := loadRe.FindStringSubmatch(s)

			indent, name, call, handle, row := g[1], g[2], g[3], g[4], g[5]
			if !handles[handle] {
				return s
			}

			shift := l.length / 16

			if strings.HasPrefix(row, "%") {
				// Computed rows index the arrays that follow the removed fields.
				v := fmt.Sprintf("%%envrow%d", dyn)
				dyn++

				return fmt.Sprintf(
					"%s%s = sub i32 %s, %d\n%s%s%s%s, i32 %s)",
					indent,
					v,
					row,
					shift,
					indent,
					name,
					call,
					handle,
					v,
				)
			}

			r, err := strconv.Atoi(row)
			if err != nil {
				failure = err
				return s
			}

			use := regexp.MustCompile(
				`extractvalue %dx\.types\.CBufRet\.\w+ ` + regexp.QuoteMeta(name) + `, (\d)\b`,
			)
			before, after := false, false

			for _, u := range use.FindAllStringSubmatch(fn, -1) {
				c, _ := strconv.Atoi(u[1])
				switch off := r*16 + c*4; {
				case off < l.start:
					before = true
				case off >= l.start+l.length:
					after = true
				default:
					failure = fmt.Errorf(
						"shader reads byte %d of EnvironmentInfo, which v4 does not have",
						off,
					)
				}
			}

			if before && after {
				failure = fmt.Errorf(
					"one load of EnvironmentInfo row %d spans the removed fields",
					r,
				)
			}

			if after {
				r -= shift
			}

			return fmt.Sprintf("%s%s%s%s, i32 %d)", indent, name, call, handle, r)
		})
	})

	if failure != nil {
		return "", failure
	}

	newSize := l.oldSize - l.length
	ll = strings.ReplaceAll(
		ll,
		fmt.Sprintf("%%dx.types.ResourceProperties { i32 13, i32 %d }", l.oldSize),
		fmt.Sprintf("%%dx.types.ResourceProperties { i32 13, i32 %d }", newSize),
	)

	meta := regexp.MustCompile(
		fmt.Sprintf(
			`(%%EnvironmentInfo\* undef, !"(?:EnvironmentInfo)?", i32 \d+, i32 \d+, i32 1, i32 )%d\b`,
			l.oldSize,
		),
	)
	if n := len(meta.FindAllString(ll, -1)); n != 1 {
		return "", fmt.Errorf("expected one EnvironmentInfo resource entry, found %d", n)
	}

	return meta.ReplaceAllString(ll, fmt.Sprintf("${1}%d", newSize)), nil
}

// convertShader returns a replacement of exactly the same size, or nil if the
// shader needs no change.
func convertShader(d *dxc, c []byte, l layout) ([]byte, error) {
	ll, err := d.disassemble(c)
	if err != nil {
		return nil, err
	}

	ll, err = rewrite(strings.ReplaceAll(ll, "\r\n", "\n"), l)
	if err != nil || ll == "" {
		return nil, err
	}

	asm, err := d.assemble(ll)
	if err != nil {
		return nil, fmt.Errorf("assemble: %w", err)
	}

	fresh := map[string][]byte{}
	for _, p := range parts(asm) {
		fresh[p.tag] = p.data
	}

	for _, drop := range []string{"STAT", "STAT ILDN"} {
		var ps []part

		for _, p := range parts(c) {
			if strings.Contains(drop, p.tag) || p.tag == "PRIV" {
				continue
			}

			if p.tag == "DXIL" || p.tag == "HASH" {
				p.data = fresh[p.tag]
			}

			ps = append(ps, p)
		}

		out := build(ps)
		if len(out) != len(c) {
			if len(out)+12 > len(c) {
				continue
			}
			// Pad with private data so no offset or size in the mmtr changes.
			out = build(append(ps, part{"PRIV", make([]byte, len(c)-len(out)-12)}))
		}

		if err := d.validate(out); err != nil {
			return nil, fmt.Errorf("validation: %w", err)
		}

		return out, nil
	}

	return nil, errors.New("rebuilt shader is larger than the original")
}
