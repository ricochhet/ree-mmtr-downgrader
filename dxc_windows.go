package main

import (
	"fmt"
	"path/filepath"
	"syscall"
	"unsafe"
)

type guid struct {
	a    uint32
	b, c uint16
	d    [8]byte
}

var (
	clsidLibrary = guid{
		0x6245d6af,
		0x66e0,
		0x48fd,
		[8]byte{0x80, 0xb4, 0x4d, 0x27, 0x17, 0x96, 0x74, 0x8c},
	}
	clsidCompiler = guid{
		0x73e22d93,
		0xe6ce,
		0x47f3,
		[8]byte{0xb5, 0xbf, 0xf0, 0x66, 0x4f, 0x39, 0xc1, 0xb0},
	}
	clsidAssembler = guid{
		0xd728db68,
		0xf903,
		0x4f80,
		[8]byte{0x94, 0xcd, 0xdc, 0xcf, 0x76, 0xec, 0x71, 0x51},
	}
	clsidValidator = guid{
		0x8ca3e215,
		0xf728,
		0x4cf3,
		[8]byte{0x8c, 0xdd, 0x88, 0xaf, 0x91, 0x75, 0x87, 0xa1},
	}
	iidLibrary = guid{
		0xe5204dc7,
		0xd18c,
		0x4c3c,
		[8]byte{0xbd, 0xfb, 0x85, 0x16, 0x73, 0x98, 0x0f, 0xe7},
	}
	iidCompiler = guid{
		0x8c210bf3,
		0x011f,
		0x4422,
		[8]byte{0x8d, 0x70, 0x6f, 0x9a, 0xcb, 0x8d, 0xb6, 0x17},
	}
	iidAssembler = guid{
		0x091f7a26,
		0x1c1f,
		0x4948,
		[8]byte{0x90, 0x4b, 0xe6, 0xe3, 0xa8, 0xa7, 0x71, 0xd5},
	}
	iidValidator = guid{
		0xa6e82bd2,
		0x1fd7,
		0x4826,
		[8]byte{0x98, 0x11, 0x28, 0x57, 0xe7, 0x97, 0xf4, 0x9a},
	}
)

// com is the memory layout of any COM object: a pointer to its method table.
type com struct{ vtbl *[16]uintptr }

// call invokes a COM method and turns a failing HRESULT into an error.
// uintptrescapes puts pointed-to arguments on the heap. Without it Go may move
// a stack variable after its address has been handed to DXC.
//
//go:uintptrescapes
func (c *com) call(method int, args ...uintptr) error {
	hr, _, _ := syscall.SyscallN(
		c.vtbl[method],
		append([]uintptr{uintptr(unsafe.Pointer(c))}, args...)...,
	)
	if int32(hr) < 0 {
		return fmt.Errorf("DXC call failed: HRESULT 0x%08x", uint32(hr))
	}

	return nil
}

//nolint:errcheck // wontfix
func (c *com) release() { syscall.SyscallN(c.vtbl[2], uintptr(unsafe.Pointer(c))) }

// bytes copies the contents of an IDxcBlob.
func (c *com) bytes() []byte {
	p, _, _ := syscall.SyscallN(c.vtbl[3], uintptr(unsafe.Pointer(c)))
	n, _, _ := syscall.SyscallN(c.vtbl[4], uintptr(unsafe.Pointer(c)))

	return append([]byte(nil), unsafe.Slice((*byte)(unsafe.Pointer(p)), int(n))...)
}

type dxc struct{ lib, compiler, assembler, validator *com }

func create(dll *syscall.DLL, clsid, iid *guid) (*com, error) {
	proc, err := dll.FindProc("DxcCreateInstance")
	if err != nil {
		return nil, err
	}

	var out *com

	hr, _, _ := proc.Call(
		uintptr(unsafe.Pointer(clsid)),
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(&out)),
	)
	if int32(hr) < 0 {
		return nil, fmt.Errorf("DxcCreateInstance: HRESULT 0x%08x", uint32(hr))
	}

	return out, nil
}

func loadDXC(dir string) (*dxc, error) {
	signer, err := syscall.LoadDLL(filepath.Join(dir, "dxil.dll"))
	if err != nil {
		return nil, fmt.Errorf("loading dxil.dll from %s: %w", dir, err)
	}

	comp, err := syscall.LoadDLL(filepath.Join(dir, "dxcompiler.dll"))
	if err != nil {
		return nil, fmt.Errorf("loading dxcompiler.dll from %s: %w", dir, err)
	}

	d := &dxc{}
	if d.lib, err = create(comp, &clsidLibrary, &iidLibrary); err != nil {
		return nil, err
	}

	if d.compiler, err = create(comp, &clsidCompiler, &iidCompiler); err != nil {
		return nil, err
	}

	if d.assembler, err = create(comp, &clsidAssembler, &iidAssembler); err != nil {
		return nil, err
	}

	d.validator, err = create(signer, &clsidValidator, &iidValidator)

	return d, err
}

func (d *dxc) blob(data []byte, codePage uintptr) (*com, error) {
	var out *com

	err := d.lib.call(
		7,
		uintptr(unsafe.Pointer(&data[0])),
		uintptr(len(data)),
		codePage,
		uintptr(unsafe.Pointer(&out)),
	)

	return out, err
}

func (d *dxc) disassemble(container []byte) (string, error) {
	in, err := d.blob(container, 0)
	if err != nil {
		return "", err
	}
	defer in.release()

	var out *com
	if err := d.compiler.call(
		5,
		uintptr(unsafe.Pointer(in)),
		uintptr(unsafe.Pointer(&out)),
	); err != nil {
		return "", err
	}
	defer out.release()

	b := out.bytes()
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}

	return string(b), nil
}

// result reads an IDxcOperationResult, returning its output blob on success.
func result(r *com) ([]byte, error) {
	var status int32
	if err := r.call(3, uintptr(unsafe.Pointer(&status))); err != nil {
		return nil, err
	}

	if status < 0 {
		var msg *com
		if r.call(5, uintptr(unsafe.Pointer(&msg))) == nil && msg != nil {
			defer msg.release()
			return nil, fmt.Errorf("%s", msg.bytes())
		}

		return nil, fmt.Errorf("HRESULT 0x%08x", uint32(status))
	}

	var out *com
	if err := r.call(4, uintptr(unsafe.Pointer(&out))); err != nil || out == nil {
		return nil, err
	}
	defer out.release()

	return out.bytes(), nil
}

func (d *dxc) assemble(ll string) ([]byte, error) {
	in, err := d.blob([]byte(ll), 65001) // UTF-8
	if err != nil {
		return nil, err
	}
	defer in.release()

	var r *com
	if err := d.assembler.call(
		3,
		uintptr(unsafe.Pointer(in)),
		uintptr(unsafe.Pointer(&r)),
	); err != nil {
		return nil, err
	}
	defer r.release()

	return result(r)
}

func (d *dxc) validate(container []byte) error {
	in, err := d.blob(container, 0)
	if err != nil {
		return err
	}
	defer in.release()

	var r *com
	if err := d.validator.call(
		3,
		uintptr(unsafe.Pointer(in)),
		0,
		uintptr(unsafe.Pointer(&r)),
	); err != nil {
		return err
	}
	defer r.release()

	_, err = result(r)

	return err
}
