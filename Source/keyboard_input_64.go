//go:build windows && (amd64 || arm64)

package main

// winKeyboardInput matches Win32 INPUT on 64-bit Windows (sizeof(INPUT) == 40 bytes).
type winKeyboardInput struct {
	Type      uint32
	_         uint32
	WVk       uint16
	WScan     uint16
	DwFlags   uint32
	Time      uint32
	ExtraInfo uintptr
	_         [8]byte
}

const (
	expectedKeyboardInputSize = 40
	expectedWVkOffset         = 8
	expectedDwFlagsOffset     = 12
	expectedExtraInfoOffset   = 24
)
