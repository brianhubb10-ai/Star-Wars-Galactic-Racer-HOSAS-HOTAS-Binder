//go:build windows && (386 || arm)

package main

// winKeyboardInput matches Win32 INPUT on 32-bit Windows (sizeof(INPUT) == 28 bytes).
type winKeyboardInput struct {
	Type      uint32
	WVk       uint16
	WScan     uint16
	DwFlags   uint32
	Time      uint32
	ExtraInfo uintptr
	_         [8]byte
}

const (
	expectedKeyboardInputSize = 28
	expectedWVkOffset         = 4
	expectedDwFlagsOffset     = 8
	expectedExtraInfoOffset   = 16
)
