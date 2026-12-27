package main

import (
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"slices"
	"unicode/utf16"

	"github.com/klauspost/compress/zstd"
)

// RE Engine PAK layout, following github.com/eigeen/ree-pak-rs.
const (
	pakExtraData = 1 << 2
	pakEncrypted = 1 << 3
	pakExtraU32  = 1 << 4
	pakChunked   = 1 << 5
	pakRemap     = 1 << 6
	pakKnown     = pakExtraData | pakEncrypted | pakExtraU32 | pakChunked | pakRemap

	entrySize   = 48
	maxFileSize = 256 << 20
)

type pakEntry struct{ offset, packed, size, attr uint64 }

type pakChunk struct {
	start  int64
	length uint32
}

type pak struct {
	path      string
	file      *os.File
	entries   map[uint64]pakEntry // only the hashes that were asked for
	blockSize uint32
	chunks    []pakChunk
}

// murmur3 is MurmurHash3 x86_32 with seed 0xFFFFFFFF.
func murmur3(b []byte) uint32 {
	mix := func(k uint32) uint32 {
		k *= 0xcc9e2d51
		return (k<<15 | k>>17) * 0x1b873593
	}
	h, n := uint32(0xffffffff), uint32(len(b))

	for ; len(b) >= 4; b = b[4:] {
		h ^= mix(le.Uint32(b))
		h = (h<<13|h>>19)*5 + 0xe6546b64
	}

	var tail [4]byte

	copy(tail[:], b)
	h ^= mix(le.Uint32(tail[:]))
	h ^= n
	h ^= h >> 16
	h *= 0x85ebca6b
	h ^= h >> 13
	h *= 0xc2b2ae35

	return h ^ h>>16
}

// pathHash is how a PAK identifies a file: hashes of the upper and lower case
// UTF-16 path, with forward slashes.
func pathHash(path string) uint64 {
	var lower, upper []byte

	for _, u := range utf16.Encode([]rune(path)) {
		if u == '\\' {
			u = '/'
		}

		l, up := u, u
		if u >= 'A' && u <= 'Z' {
			l += 'a' - 'A'
		}

		if u >= 'a' && u <= 'z' {
			up -= 'a' - 'A'
		}

		lower = le.AppendUint16(lower, l)
		upper = le.AppendUint16(upper, up)
	}

	return uint64(murmur3(upper))<<32 | uint64(murmur3(lower))
}

// leInt reads a little endian big integer.
func leInt(b []byte) *big.Int {
	r := slices.Clone(b)
	slices.Reverse(r)

	return new(big.Int).SetBytes(r)
}

var (
	tableModulus = leInt([]byte{
		0x7D, 0x0B, 0xF8, 0xC1, 0x7C, 0x23, 0xFD, 0x3B, 0xD4, 0x75, 0x16, 0xD2, 0x33, 0x21,
		0xD8, 0x10, 0x71, 0xF9, 0x7C, 0xD1, 0x34, 0x93, 0xBA, 0x77, 0x26, 0xFC, 0xAB, 0x2C,
		0xEE, 0xDA, 0xD9, 0x1C, 0x89, 0xE7, 0x29, 0x7B, 0xDD, 0x8A, 0xAE, 0x50, 0x39, 0xB6,
		0x01, 0x6D, 0x21, 0x89, 0x5D, 0xA5, 0xA1, 0x3E, 0xA2, 0xC0, 0x8C, 0x93, 0x13, 0x36,
		0x65, 0xEB, 0xE8, 0xDF, 0x06, 0x17, 0x67, 0x96, 0x06, 0x2B, 0xAC, 0x23, 0xED, 0x8C,
		0xB7, 0x8B, 0x90, 0xAD, 0xEA, 0x71, 0xC4, 0x40, 0x44, 0x9D, 0x1C, 0x7B, 0xBA, 0xC4,
		0xB6, 0x2D, 0xD6, 0xD2, 0x4B, 0x62, 0xD6, 0x26, 0xFC, 0x74, 0x20, 0x07, 0xEC, 0xE3,
		0x59, 0x9A, 0xE6, 0xAF, 0xB9, 0xA8, 0x35, 0x8B, 0xE0, 0xE8, 0xD3, 0xCD, 0x45, 0x65,
		0xB0, 0x91, 0xC4, 0x95, 0x1B, 0xF3, 0x23, 0x1E, 0xC6, 0x71, 0xCF, 0x3E, 0x35, 0x2D,
		0x6B, 0xE3, 0x00,
	})
	tableExponent   = leInt([]byte{0x01, 0x00, 0x01, 0x00})
	resourceModulus = leInt([]byte{
		0x13, 0xD7, 0x9C, 0x89, 0x88, 0x91, 0x48, 0x10, 0xD7, 0xAA, 0x78, 0xAE, 0xF8, 0x59,
		0xDF, 0x7D, 0x3C, 0x43, 0xA0, 0xD0, 0xBB, 0x36, 0x77, 0xB5, 0xF0, 0x5C, 0x02, 0xAF,
		0x65, 0xD8, 0x77, 0x03, 0x00,
	})
	resourceExponent = leInt([]byte{
		0xC0, 0xC2, 0x77, 0x1F, 0x5B, 0x34, 0x6A, 0x01, 0xC7, 0xD4, 0xD7, 0x85, 0x2E, 0x42,
		0x2B, 0x3B, 0x16, 0x3A, 0x17, 0x13, 0x16, 0xEA, 0x83, 0x30, 0x30, 0xDF, 0x3F, 0xF4,
		0x25, 0x93, 0x20, 0x01, 0x00,
	})
)

// cryptTable decrypts (or encrypts) an entry table.
func cryptTable(table, raw []byte) {
	k := new(big.Int).Exp(leInt(raw), tableExponent, tableModulus).Bytes()
	slices.Reverse(k)

	var key [129]byte

	copy(key[:], k)

	for i := range table {
		table[i] ^= byte(i + int(key[i%32])*int(key[i%29]))
	}
}

func decryptResource(data []byte) ([]byte, error) {
	if len(data) < 8 {
		return nil, errors.New("encrypted entry is too short")
	}

	var out []byte

	for data = data[8:]; len(data) >= 128; data = data[128:] {
		m := new(big.Int).Exp(leInt(data[:64]), resourceExponent, resourceModulus)
		if m.Sign() == 0 {
			return nil, errors.New("invalid resource key")
		}

		if q := new(big.Int).Quo(leInt(data[64:128]), m); q.Sign() != 0 {
			out = le.AppendUint64(out, q.Uint64())
		}
	}

	return bytes.TrimRight(out, "\x00"), nil
}

// openPak reads a PAK's table of contents, keeping the wanted entries.
func openPak(path string, wanted map[uint64]bool) (*pak, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	p := &pak{path: path, file: f, entries: map[uint64]pakEntry{}}
	if err := p.index(wanted); err != nil {
		f.Close()
		return nil, err
	}

	return p, nil
}

func (p *pak) index(wanted map[uint64]bool) error {
	info, err := p.file.Stat()
	if err != nil {
		return err
	}

	r := io.NewSectionReader(p.file, 0, info.Size())
	read := func(n int64) ([]byte, error) {
		if n < 0 || n > info.Size() {
			return nil, errors.New("pak is truncated or damaged")
		}

		b := make([]byte, n)
		_, err := io.ReadFull(r, b)

		return b, err
	}

	h, err := read(16)
	if err != nil {
		return err
	}

	if string(h[:4]) != "KPKA" {
		return errors.New("not a pak file")
	}

	features := le.Uint16(h[6:])
	if h[4] != 4 || h[5] > 2 || features&^pakKnown != 0 {
		return fmt.Errorf("unsupported pak version %d.%d, features 0x%x", h[4], h[5], features)
	}

	table, err := read(int64(le.Uint32(h[8:])) * entrySize)
	if err != nil {
		return err
	}

	skip := int64(0)
	if features&pakExtraU32 != 0 {
		skip += 4
	}

	if features&pakExtraData != 0 {
		skip += 9
	}

	if _, err := read(skip); err != nil {
		return err
	}

	if features&pakRemap != 0 {
		n, err := read(8)
		if err != nil {
			return err
		}

		if _, err := read(int64(le.Uint64(n)) * 16); err != nil {
			return err
		}
	}

	if features&pakEncrypted != 0 {
		key, err := read(128)
		if err != nil {
			return err
		}

		cryptTable(table, key)
	}

	if features&pakChunked != 0 {
		head, err := read(8)
		if err != nil {
			return err
		}

		p.blockSize = le.Uint32(head)

		list, err := read(int64(le.Uint32(head[4:])) * 8)
		if err != nil {
			return err
		}

		for ; len(list) > 0; list = list[8:] {
			meta := le.Uint32(list[4:])
			start := int64(meta&0x3ff)<<32 | int64(le.Uint32(list))
			p.chunks = append(p.chunks, pakChunk{start, meta >> 10})
		}
	}

	for e := table; len(e) >= entrySize; e = e[entrySize:] {
		hash := uint64(le.Uint32(e[4:]))<<32 | uint64(le.Uint32(e))
		if wanted[hash] {
			p.entries[hash] = pakEntry{
				le.Uint64(e[8:]), le.Uint64(e[16:]), le.Uint64(e[24:]), le.Uint64(e[32:]),
			}
		}
	}

	return nil
}

func unzstd(b []byte) ([]byte, error) {
	d, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(maxFileSize))
	if err != nil {
		return nil, err
	}
	defer d.Close()

	return d.DecodeAll(b, nil)
}

func (p *pak) at(off int64, n uint64) ([]byte, error) {
	if n > maxFileSize {
		return nil, errors.New("pak entry is implausibly large")
	}

	b := make([]byte, n)
	_, err := p.file.ReadAt(b, off)

	return b, err
}

// chunked joins the blocks of an entry whose offset is a chunk index.
func (p *pak) chunked(e pakEntry) ([]byte, error) {
	total := e.size
	if total == 0 {
		total = e.packed
	}

	var out []byte

	for i := e.offset; uint64(len(out)) < total; i++ {
		if total > maxFileSize || i >= uint64(len(p.chunks)) {
			return nil, errors.New("pak chunk table does not cover the entry")
		}

		c := p.chunks[i]

		b, err := p.at(c.start, uint64(c.length))
		if err != nil {
			return nil, err
		}

		if c.length != p.blockSize {
			if b, err = unzstd(b); err != nil {
				return nil, err
			}
		}

		if len(b) == 0 {
			return nil, errors.New("empty pak chunk")
		}

		out = append(out, b...)
	}

	return out[:total], nil
}

// read returns an entry's decrypted and decompressed contents.
func (p *pak) read(e pakEntry) ([]byte, error) {
	var (
		data []byte
		err  error
	)

	if e.attr&(1<<24) != 0 {
		data, err = p.chunked(e)
	} else {
		data, err = p.at(int64(e.offset), e.packed)
	}

	if err != nil {
		return nil, err
	}

	if e.attr&0xff0000 != 0 {
		if data, err = decryptResource(data); err != nil {
			return nil, err
		}
	}

	switch e.attr & 0xf {
	case 0:
		return data, nil
	case 1:
		return io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(data)), maxFileSize))
	case 2:
		return unzstd(data)
	default:
		return nil, fmt.Errorf("unknown pak compression %d", e.attr&0xf)
	}
}
