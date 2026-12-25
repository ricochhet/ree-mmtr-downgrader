package main

import (
	"encoding/binary"
	"math"
	"math/bits"
)

var le = binary.LittleEndian

// trailerHash is XXH64 with seed 0xFFFFFFFF, stored after every shader in a mmtr.
func trailerHash(b []byte) uint64 {
	const (
		p1 uint64 = 11400714785074694791
		p2 uint64 = 14029467366897019727
		p3 uint64 = 1609587929392839161
		p4 uint64 = 9650029242287828579
		p5 uint64 = 2870177450012600261
	)

	seed := uint64(0xffffffff)
	round := func(a, v uint64) uint64 { return bits.RotateLeft64(a+v*p2, 31) * p1 }
	n := len(b)

	var h uint64

	if n >= 32 {
		a, c, d, e := seed, seed, seed, seed
		a += p1
		a += p2
		c += p2
		e -= p1

		for ; len(b) >= 32; b = b[32:] {
			a = round(a, le.Uint64(b))
			c = round(c, le.Uint64(b[8:]))
			d = round(d, le.Uint64(b[16:]))
			e = round(e, le.Uint64(b[24:]))
		}

		h = bits.RotateLeft64(
			a,
			1,
		) + bits.RotateLeft64(
			c,
			7,
		) + bits.RotateLeft64(
			d,
			12,
		) + bits.RotateLeft64(
			e,
			18,
		)
		for _, v := range []uint64{a, c, d, e} {
			h = (h^round(0, v))*p1 + p4
		}
	} else {
		h = seed + p5
	}

	h += uint64(n)
	for ; len(b) >= 8; b = b[8:] {
		h = bits.RotateLeft64(h^round(0, le.Uint64(b)), 27)*p1 + p4
	}

	if len(b) >= 4 {
		h = bits.RotateLeft64(h^uint64(le.Uint32(b))*p1, 23)*p2 + p3
		b = b[4:]
	}

	for _, c := range b {
		h = bits.RotateLeft64(h^uint64(c)*p5, 11) * p1
	}

	h ^= h >> 33
	h *= p2
	h ^= h >> 29
	h *= p3

	return h ^ h>>32
}

// containerHash is the modified MD5 that signs DXBC/DXIL containers.
func containerHash(c []byte) [16]byte {
	m := c[20:]
	st := [4]uint32{0x67452301, 0xefcdab89, 0x98badcfe, 0x10325476}
	shifts := [4][4]int{{7, 12, 17, 22}, {5, 9, 14, 20}, {4, 11, 16, 23}, {6, 10, 15, 21}}

	var k [64]uint32
	for i := range k {
		k[i] = uint32(math.Abs(math.Sin(float64(i+1))) * (1 << 32))
	}

	block := func(p []byte) {
		a, b, c, d := st[0], st[1], st[2], st[3]

		for i := range 64 {
			var (
				f uint32
				g int
			)

			switch i / 16 {
			case 0:
				f, g = (b&c)|(^b&d), i
			case 1:
				f, g = (d&b)|(^d&c), (5*i+1)%16
			case 2:
				f, g = b^c^d, (3*i+5)%16
			default:
				f, g = c^(b|^d), (7*i)%16
			}

			f += a + k[i] + le.Uint32(p[g*4:])
			a, d, c = d, c, b
			b += bits.RotateLeft32(f, shifts[i/16][i%4])
		}

		st[0] += a
		st[1] += b
		st[2] += c
		st[3] += d
	}
	n := uint32(len(m)) * 8
	last := (n >> 2) | 1

	full := len(m) / 64 * 64
	for i := 0; i < full; i += 64 {
		block(m[i:])
	}

	rem := m[full:]

	var tail [64]byte
	if len(rem) >= 56 {
		copy(tail[:], rem)
		tail[len(rem)] = 0x80
		block(tail[:])
		tail = [64]byte{}
		le.PutUint32(tail[:], n)
	} else {
		le.PutUint32(tail[:], n)
		copy(tail[4:], rem)
		tail[4+len(rem)] = 0x80
	}

	le.PutUint32(tail[60:], last)
	block(tail[:])

	var out [16]byte
	for i, v := range st {
		le.PutUint32(out[i*4:], v)
	}

	return out
}
