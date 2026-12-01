//go:build windows

package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
)

func TestBindingsCopyOnWriteNoRace(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	a := &appState{
		cfg:           defaultConfig(),
		controls:      make(map[int]uintptr),
		comboOptions:  make(map[int][]string),
		comboSelected: make(map[int]int),
		keyboardDown:  make(map[uint16]bool),
		stopCh:        make(chan struct{}),
	}
	a.profiles = defaultProfileCollection(a.cfg)
	app = a

	// Snapshot immutability check: an earlier Bindings map must not mutate when
	// drainLearn / clearBinding write new entries.
	a.cfg.Bindings = map[string]binding{"INIT": {Kind: "button", DeviceID: 0, Button: 1}}
	initialSnap := a.cfg.Bindings

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Simulated 1000 Hz pollLoop reader iterating c.Bindings after releasing cfgMu.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				a.cfgMu.RLock()
				c := a.cfg
				a.cfgMu.RUnlock()
				for k, b := range c.Bindings {
					if k == "" || b.Kind != "button" {
						t.Errorf("corrupt binding entry in snapshot: k=%q b=%+v", k, b)
					}
				}
			}
		}
	}()

	// Concurrent UI mutations via drainLearn and clearBinding.
	for i := 0; i < 100; i++ {
		key := fmt.Sprintf("BTN_%d", i%8)
		a.pendingMu.Lock()
		a.learnQueue = append(a.learnQueue, learnResult{
			Key:     key,
			Binding: binding{Kind: "button", DeviceID: 0, Button: i % 16},
			OK:      true,
		})
		a.pendingMu.Unlock()
		a.drainLearn()
		a.clearBinding(key, "Test")
	}

	close(stop)
	wg.Wait()

	if len(initialSnap) != 1 || initialSnap["INIT"].Button != 1 {
		t.Fatalf("initial Bindings snapshot was mutated in place: %+v", initialSnap)
	}
}

func TestAtomicWriteFileAndCorruptProfileBackup(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	// Verify atomicWriteFile replaces existing contents cleanly with no leftover .tmp files.
	target := filepath.Join(tmp, "GalacticRacerHOSAS", "test_atomic.json")
	if err := atomicWriteFile(target, []byte(`{"step":1}`)); err != nil {
		t.Fatalf("first atomicWriteFile failed: %v", err)
	}
	if err := atomicWriteFile(target, []byte(`{"step":2}`)); err != nil {
		t.Fatalf("overwrite atomicWriteFile failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != `{"step":2}` {
		t.Fatalf("unexpected atomic file contents: %q err=%v", string(got), err)
	}
	entries, _ := os.ReadDir(filepath.Dir(target))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("lingering temp file after atomicWriteFile: %s", e.Name())
		}
	}

	// Verify corrupt hosas_profiles.json is backed up to .corrupt and saving stays enabled.
	corruptPayload := []byte(`{"version":1,"active":9,"slots":[corrupt`)
	if err := atomicWriteFile(profilesFilePath(), corruptPayload); err != nil {
		t.Fatal(err)
	}
	a := &appState{
		cfg:           defaultConfig(),
		controls:      make(map[int]uintptr),
		comboOptions:  make(map[int][]string),
		comboSelected: make(map[int]int),
		keyboardDown:  make(map[uint16]bool),
		stopCh:        make(chan struct{}),
	}
	app = a
	err = a.loadProfiles()
	if err == nil {
		t.Fatal("expected loadProfiles to report corrupt profile error")
	}
	if a.profileSaveDisabled {
		t.Fatal("expected profileSaveDisabled=false once .corrupt backup succeeds")
	}
	backupBytes, bErr := os.ReadFile(profilesFilePath() + ".corrupt")
	if bErr != nil || string(backupBytes) != string(corruptPayload) {
		t.Fatalf("corrupt backup mismatch: err=%v got=%q", bErr, string(backupBytes))
	}
	// Saving after recovery should succeed and write a valid v1 profiles file.
	saveConfig()
	reloadedBytes, err := os.ReadFile(profilesFilePath())
	if err != nil {
		t.Fatalf("failed reading recovered profiles file: %v", err)
	}
	if _, err := readProfileCollection(reloadedBytes); err != nil {
		t.Fatalf("recovered profiles file is invalid: %v", err)
	}
}

func TestSaveConfigAndProfileRoundTripMultiSlot(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	a := &appState{
		cfg:           defaultConfig(),
		controls:      make(map[int]uintptr),
		comboOptions:  make(map[int][]string),
		comboSelected: make(map[int]int),
		keyboardDown:  make(map[uint16]bool),
		stopCh:        make(chan struct{}),
	}
	a.cfg.ControlMode = "HOTAS"
	a.profiles = defaultProfileCollection(a.cfg)
	slot2 := defaultConfig()
	slot2.ControlMode = "WHEEL"
	a.profiles.Slots[1] = &slot2
	app = a

	saveConfig()

	b := &appState{
		cfg:          defaultConfig(),
		controls:     make(map[int]uintptr),
		keyboardDown: make(map[uint16]bool),
		stopCh:       make(chan struct{}),
	}
	if err := b.loadProfiles(); err != nil {
		t.Fatalf("loadProfiles failed: %v", err)
	}
	if b.profiles.Slots[0] == nil || b.profiles.Slots[0].ControlMode != "HOTAS" {
		t.Fatalf("slot 1 lost: %+v", b.profiles.Slots[0])
	}
	if b.profiles.Slots[1] == nil || b.profiles.Slots[1].ControlMode != "WHEEL" {
		t.Fatalf("slot 2 lost: %+v", b.profiles.Slots[1])
	}
}

func TestNoCWDPlantingForDLLOrHelper(t *testing.T) {
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	untrustedDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(untrustedDir, "ViGEmClient.dll"), []byte("decoy"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(untrustedDir, "GalacticRacerWinMMHelper.exe"), []byte("decoy"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(untrustedDir); err != nil {
		t.Fatal(err)
	}

	normUntrusted := strings.ToLower(filepath.Clean(untrustedDir))
	candidates := vigemDLLCandidates()
	if len(candidates) == 0 {
		t.Fatal("vigemDLLCandidates returned no trusted candidates")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wantExeDir := strings.ToLower(filepath.Clean(filepath.Join(filepath.Dir(exe), "ViGEmClient.dll")))
	foundExeDir := false
	for _, c := range candidates {
		clean := strings.ToLower(filepath.Clean(c))
		if strings.HasPrefix(clean, normUntrusted) {
			t.Fatalf("vigemDLLCandidates included untrusted CWD path: %s", c)
		}
		if clean == wantExeDir {
			foundExeDir = true
		}
	}
	if !foundExeDir {
		t.Fatalf("vigemDLLCandidates missing executable directory candidate %q; got %v", wantExeDir, candidates)
	}
	if hp := winMMHelperPath(); hp != "" && strings.HasPrefix(strings.ToLower(filepath.Clean(hp)), normUntrusted) {
		t.Fatalf("winMMHelperPath resolved to untrusted CWD decoy: %s", hp)
	}
}

func TestKeyboardInputStructSizeAndFlags(t *testing.T) {
	// Win32 INPUT must match exact architecture ABI (40 bytes on 64-bit, 28 bytes on 32-bit).
	var sample winKeyboardInput
	if sz := unsafe.Sizeof(sample); sz != expectedKeyboardInputSize {
		t.Fatalf("sizeof(winKeyboardInput) = %d, want %d", sz, expectedKeyboardInputSize)
	}
	if off := unsafe.Offsetof(sample.WVk); off != expectedWVkOffset {
		t.Fatalf("Offsetof(WVk) = %d, want %d", off, expectedWVkOffset)
	}
	if off := unsafe.Offsetof(sample.DwFlags); off != expectedDwFlagsOffset {
		t.Fatalf("Offsetof(DwFlags) = %d, want %d", off, expectedDwFlagsOffset)
	}
	if off := unsafe.Offsetof(sample.ExtraInfo); off != expectedExtraInfoOffset {
		t.Fatalf("Offsetof(ExtraInfo) = %d, want %d", off, expectedExtraInfoOffset)
	}
	delDown := buildKeyboardInput(0x2E, 0x53, true)
	if delDown.Type != INPUT_KEYBOARD || delDown.WScan != 0x53 || delDown.DwFlags != KEYEVENTF_EXTENDEDKEY {
		t.Fatalf("unexpected Delete keydown INPUT: %+v", delDown)
	}
	delUp := buildKeyboardInput(0x2E, 0x53, false)
	if delUp.DwFlags != (KEYEVENTF_EXTENDEDKEY | KEYEVENTF_KEYUP) {
		t.Fatalf("unexpected Delete keyup flags: 0x%X", delUp.DwFlags)
	}
	wDown := buildKeyboardInput('W', 0x11, true)
	if wDown.DwFlags != 0 || wDown.WScan != 0x11 {
		t.Fatalf("unexpected W keydown INPUT: %+v", wDown)
	}
}

func TestPOVCenteredHandles16BitAnd32BitSentinels(t *testing.T) {
	for _, centered := range []uint32{0xFFFFFFFF, 0xFFFF, 0x0001FFFF} {
		if !isPOVCentered(centered) {
			t.Errorf("isPOVCentered(0x%X) = false, want true", centered)
		}
	}
	for _, pressed := range []uint32{0, 4500, 9000, 18000, 27000, 31500} {
		if isPOVCentered(pressed) {
			t.Errorf("isPOVCentered(%d) = true, want false", pressed)
		}
	}

	// Verify bindingPressed does not treat 0xFFFF as pressed.
	b := binding{Kind: "pov", Backend: "DirectInput", DIGUID: "G1", POVIndex: 0, POV: 0}
	diStates := map[string]diJoyState{"G1": {POV: [4]uint32{0xFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0xFFFFFFFF}}}
	diOK := map[string]bool{"G1": true}
	if bindingPressed(b, nil, nil, diStates, diOK) {
		t.Fatal("bindingPressed treated 0xFFFF centered POV hat as pressed")
	}

	// Verify detectDirectInputLearn ignores transition to 0xFFFF centered sentinel.
	base := map[string]diJoyState{"G1": {POV: [4]uint32{0xFFFFFFFF, 0xFFFFFFFF, 0xFFFFFFFF, 0xFFFFFFFF}}}
	snaps := []diFullSnapshot{{GUID: "G1", Name: "Stick", State: diStates["G1"]}}
	if _, ok := detectDirectInputLearn(base, snaps); ok {
		t.Fatal("detectDirectInputLearn falsely learned 0xFFFF centered hat")
	}
}

func TestWinMMFallbackClearsStaleDirectInputGUID(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	a := &appState{
		cfg:           defaultConfig(),
		controls:      make(map[int]uintptr),
		comboOptions:  make(map[int][]string),
		comboSelected: make(map[int]int),
		keyboardDown:  make(map[uint16]bool),
		stopCh:        make(chan struct{}),
	}
	a.cfg.LeftDIGUID = "STALE-LEFT-GUID"
	a.cfg.RightDIGUID = "STALE-RIGHT-GUID"
	a.cfg.DrivingWheel.Wheel.DIGUID = "STALE-WHEEL-GUID"
	a.profiles = defaultProfileCollection(a.cfg)
	app = a

	a.pendingMu.Lock()
	a.detectQueue = []detectResult{
		{Side: "Left", DeviceID: 0, Axis: 1, UseDirectInput: false, OK: true},
		{Side: "Right", DeviceID: 1, Axis: 1, UseDirectInput: false, OK: true},
		{Side: "Wheel Steering", DeviceID: 2, Axis: 0, UseDirectInput: false, OK: true},
	}
	a.pendingMu.Unlock()
	a.drainDetect()

	if a.cfg.LeftDIGUID != "" || a.cfg.RightDIGUID != "" || a.cfg.DrivingWheel.Wheel.DIGUID != "" {
		t.Fatalf("stale DirectInput GUIDs not cleared on WinMM fallback: L=%q R=%q W=%q",
			a.cfg.LeftDIGUID, a.cfg.RightDIGUID, a.cfg.DrivingWheel.Wheel.DIGUID)
	}
}

func TestFloatToStickAndClampNaNInfSafety(t *testing.T) {
	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if got := floatToStick(bad); got != 0 {
			t.Fatalf("floatToStick(%v) = %d, want 0", bad, got)
		}
		if got := clamp(bad, -1, 1); math.IsNaN(got) || math.IsInf(got, 0) {
			t.Fatalf("clamp(%v, -1, 1) = %v, want finite", bad, got)
		}
	}
	if got := floatToStick(-1); got != -32768 {
		t.Fatalf("floatToStick(-1) = %d, want -32768", got)
	}
	if got := floatToStick(1); got != 32767 {
		t.Fatalf("floatToStick(1) = %d, want 32767", got)
	}
}

func TestReadConfiguredAxisCachedUsesSnapshot(t *testing.T) {
	a := &appState{}
	diStates := map[string]diJoyState{
		"GUID-STICK": {X: 32767, Y: -32768},
	}
	diOK := map[string]bool{"GUID-STICK": true}

	vx, okX := a.readConfiguredAxisCached("DirectInput", "GUID-STICK", -1, 0, false, nil, nil, diStates, diOK)
	vy, okY := a.readConfiguredAxisCached("DirectInput", "GUID-STICK", -1, 1, false, nil, nil, diStates, diOK)
	if !okX || !okY {
		t.Fatalf("expected cached DirectInput reads to succeed: okX=%v okY=%v", okX, okY)
	}
	if math.Abs(vx-1.0) > 1e-3 || math.Abs(vy-(-1.0)) > 1e-3 {
		t.Fatalf("unexpected cached axis values: vx=%.4f vy=%.4f", vx, vy)
	}
}

func TestParseWinMMBatchReply(t *testing.T) {
	raw := `[
		{"slot":0,"ok":true,"result":0,"name":"VKB Gladiator","xmin":0,"xmax":65535,"num_axes":6,"num_buttons":32},
		{"slot":1,"ok":false,"result":165,"name":""},
		{"slot":2,"ok":true,"result":0,"name":"   ","xmin":0,"xmax":65535}
	]`
	devs, err := parseWinMMBatchReply([]byte(raw))
	if err != nil {
		t.Fatalf("parseWinMMBatchReply failed: %v", err)
	}
	if len(devs) != 2 {
		t.Fatalf("got %d devices, want 2", len(devs))
	}
	if devs[0].ID != 0 || devs[0].Name != "VKB Gladiator" {
		t.Fatalf("unexpected dev[0]: %+v", devs[0])
	}
	if devs[1].ID != 2 || devs[1].Name != "Joystick 2" {
		t.Fatalf("unexpected fallback name dev[1]: %+v", devs[1])
	}
}

func TestResetDeadzoneMatchesInitAxisProfiles(t *testing.T) {
	c := defaultConfig()
	c.Tuning = nil
	initAxisProfiles(&c)
	for _, entry := range axisTuneNames {
		want := defaultDeadzoneForProfile(entry.Key)
		if got := c.Tuning[entry.Key].Deadzone; got != want {
			t.Errorf("profile %q: initAxisProfiles Deadzone=%d != defaultDeadzoneForProfile=%d", entry.Key, got, want)
		}
	}
}

func TestNewerProfileVersionPreservedWithoutOverwrite(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	futurePayload := []byte(`{"version":2,"active":1,"slots":[{"control_mode":"HOSAS"}]}`)
	if err := atomicWriteFile(profilesFilePath(), futurePayload); err != nil {
		t.Fatal(err)
	}
	a := &appState{
		cfg:           defaultConfig(),
		controls:      make(map[int]uintptr),
		comboOptions:  make(map[int][]string),
		comboSelected: make(map[int]int),
		keyboardDown:  make(map[uint16]bool),
		stopCh:        make(chan struct{}),
	}
	app = a
	err := a.loadProfiles()
	if err == nil || !strings.Contains(err.Error(), "v2") {
		t.Fatalf("expected loadProfiles to return v2 schema warning, got: %v", err)
	}
	disabled, reason := a.profilesDisabledReason()
	if !disabled || !strings.Contains(reason, "v2") {
		t.Fatalf("expected profileSaveDisabled=true with v2 reason, got disabled=%v reason=%q", disabled, reason)
	}
	// First saveConfig posts the warning once; subsequent saves must not spam statusQueue.
	saveConfig()
	saveConfig()
	a.pendingMu.Lock()
	warnCount := len(a.statusQueue)
	firstWarn := ""
	if warnCount > 0 {
		firstWarn = a.statusQueue[0]
	}
	a.pendingMu.Unlock()
	if warnCount != 1 || !strings.Contains(firstWarn, "v2") {
		t.Fatalf("expected exactly 1 v2 warning on repeated saves, got count=%d first=%q", warnCount, firstWarn)
	}
	after, err := os.ReadFile(profilesFilePath())
	if err != nil || string(after) != string(futurePayload) {
		t.Fatalf("newer version profiles file was modified: err=%v got=%q", err, string(after))
	}
	if _, err := os.Stat(profilesFilePath() + ".corrupt"); !os.IsNotExist(err) {
		t.Fatal("newer schema version should not be quarantined as .corrupt")
	}
}

func TestCorruptBackupDoesNotOverwritePreviousBackup(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	first := []byte(`corrupt-one`)
	second := []byte(`corrupt-two`)
	p := profilesFilePath()
	if err := atomicWriteFile(p+".corrupt", first); err != nil {
		t.Fatal(err)
	}
	if err := atomicWriteFile(p, second); err != nil {
		t.Fatal(err)
	}
	a := &appState{
		cfg:          defaultConfig(),
		controls:     make(map[int]uintptr),
		keyboardDown: make(map[uint16]bool),
		stopCh:       make(chan struct{}),
	}
	_ = a.loadProfiles()

	stillFirst, err := os.ReadFile(p + ".corrupt")
	if err != nil || string(stillFirst) != string(first) {
		t.Fatalf("previous .corrupt backup was overwritten: err=%v got=%q", err, string(stillFirst))
	}
	entries, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		t.Fatal(err)
	}
	corruptCount := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".corrupt") {
			corruptCount++
		}
	}
	if corruptCount < 2 {
		t.Fatalf("expected timestamped second .corrupt backup, found %d .corrupt files", corruptCount)
	}
}

func TestWinMMPOVCenteredHandles32BitSentinel(t *testing.T) {
	b := binding{Kind: "pov", Backend: "WinMM", DeviceID: 0, POV: 0}
	for _, sentinel := range []uint32{0xFFFF, 0xFFFFFFFF} {
		states := map[int]joyInfoEx{0: {POV: sentinel}}
		oks := map[int]bool{0: true}
		if bindingPressed(b, states, oks, nil, nil) {
			t.Fatalf("WinMM bindingPressed treated sentinel 0x%X as pressed", sentinel)
		}
	}
	statesPressed := map[int]joyInfoEx{0: {POV: 0}}
	oks := map[int]bool{0: true}
	if !bindingPressed(b, statesPressed, oks, nil, nil) {
		t.Fatal("WinMM bindingPressed failed to detect POV angle 0 as pressed")
	}
}

func TestSyncConfigSkipsStaleWinMMDevicesWhileRefreshPending(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	a := &appState{
		cfg:              defaultConfig(),
		uiReady:          true,
		controls:         make(map[int]uintptr),
		comboOptions:     make(map[int][]string),
		comboSelected:    make(map[int]int),
		deviceComboIDs:   make(map[int][]int),
		deviceComboGUIDs: make(map[int][]string),
		keyboardDown:     make(map[uint16]bool),
		stopCh:           make(chan struct{}),
	}
	a.cfg.InputBackend = "WinMM"
	a.cfg.LeftID = 3
	a.cfg.RightID = 4
	a.comboSelected[idInputBackend] = 2 // WinMM
	// Stale/empty combo lists while async WinMM refresh is in flight.
	a.devicesRefreshPending.Store(true)
	app = a

	a.syncConfigFromUI()
	if a.cfg.LeftID != 3 || a.cfg.RightID != 4 {
		t.Fatalf("syncConfigFromUI overwrote WinMM device IDs during pending refresh: LeftID=%d RightID=%d", a.cfg.LeftID, a.cfg.RightID)
	}
}

func TestSwitchProfileAndSaveConfigConcurrencyNoRace(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	a := &appState{
		cfg:              defaultConfig(),
		controls:         make(map[int]uintptr),
		comboOptions:     make(map[int][]string),
		comboSelected:    make(map[int]int),
		deviceComboIDs:   make(map[int][]int),
		deviceComboGUIDs: make(map[int][]string),
		keyboardDown:     make(map[uint16]bool),
		stopCh:           make(chan struct{}),
	}
	a.cfg.ControlMode = "HOSAS"
	a.profiles = defaultProfileCollection(a.cfg)
	slot2 := defaultConfig()
	slot2.ControlMode = "WHEEL"
	a.profiles.Slots[1] = &slot2
	app = a

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Real pollTick goroutine running concurrently with profile switches and saves.
	wg.Add(1)
	go func() {
		defer wg.Done()
		s := newPollScratch()
		for {
			select {
			case <-stop:
				return
			default:
				_ = a.pollTick(s)
			}
		}
	}()

	// Concurrent saveConfig calls racing with profile switches.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			saveConfig()
		}
	}()

	for i := 0; i < 10; i++ {
		if i%2 == 0 {
			a.switchProfile(2)
		} else {
			a.switchProfile(1)
		}
	}

	close(stop)
	wg.Wait()

	// Verify active state AND reload hosas_profiles.json from disk to confirm
	// both slots survived concurrent switching and saving intact.
	active := a.activeProfileNumber()
	a.cfgMu.RLock()
	mode := a.cfg.ControlMode
	a.cfgMu.RUnlock()
	if (active == 1 && mode != "HOSAS") || (active == 2 && mode != "WHEEL") {
		t.Fatalf("active profile (%d) and cfg.ControlMode (%q) diverged after concurrent switches", active, mode)
	}
	diskBytes, err := os.ReadFile(profilesFilePath())
	if err != nil {
		t.Fatalf("failed to read hosas_profiles.json after concurrent switches: %v", err)
	}
	reloaded, err := readProfileCollection(diskBytes)
	if err != nil {
		t.Fatalf("hosas_profiles.json invalid after concurrent switches: %v", err)
	}
	if reloaded.Active != active {
		t.Fatalf("on-disk active=%d != in-memory active=%d", reloaded.Active, active)
	}
	if reloaded.Slots[0] == nil || reloaded.Slots[0].ControlMode != "HOSAS" {
		t.Fatalf("on-disk slot 1 corrupted: %+v", reloaded.Slots[0])
	}
	if reloaded.Slots[1] == nil || reloaded.Slots[1].ControlMode != "WHEEL" {
		t.Fatalf("on-disk slot 2 corrupted: %+v", reloaded.Slots[1])
	}
}

func TestSyncConfigPreservesAutoWinMMFallbackAndAllowsNoneUnassign(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	a := &appState{
		cfg:              defaultConfig(),
		controls:         make(map[int]uintptr),
		comboOptions:     make(map[int][]string),
		comboSelected:    make(map[int]int),
		deviceComboIDs:   make(map[int][]int),
		deviceComboGUIDs: make(map[int][]string),
		keyboardDown:     make(map[uint16]bool),
		stopCh:           make(chan struct{}),
	}
	a.cfg.InputBackend = "Auto"
	a.cfg.LeftDIGUID = ""
	a.cfg.LeftID = 2
	app = a

	// populateCombos + applyConfigToUI creates a synthetic "WinMM Fallback [ID 2]"
	// entry in Auto mode and selects it, so syncConfigFromUI preserves LeftID=2.
	a.populateCombos()
	a.applyConfigToUI()
	a.uiReady = true
	a.syncConfigFromUI()
	if a.cfg.LeftDIGUID != "" || a.cfg.LeftID != 2 {
		t.Fatalf("Auto WinMM fallback was not preserved: LeftDIGUID=%q LeftID=%d (want \"\", 2)", a.cfg.LeftDIGUID, a.cfg.LeftID)
	}

	// Inverse test: explicitly selecting index 0 ("None") MUST unassign LeftID to -1.
	comboSetIndex(idLeftDevice, 0)
	a.syncConfigFromUI()
	if a.cfg.LeftDIGUID != "" || a.cfg.LeftID != -1 {
		t.Fatalf("selecting None in Auto mode did not unassign LeftID: LeftDIGUID=%q LeftID=%d", a.cfg.LeftDIGUID, a.cfg.LeftID)
	}
}

func TestSyncConfigDirectInputModeDoesNotPreserveWinMMID(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	a := &appState{
		cfg:              defaultConfig(),
		controls:         make(map[int]uintptr),
		comboOptions:     make(map[int][]string),
		comboSelected:    make(map[int]int),
		deviceComboIDs:   make(map[int][]int),
		deviceComboGUIDs: make(map[int][]string),
		keyboardDown:     make(map[uint16]bool),
		stopCh:           make(chan struct{}),
	}
	a.cfg.InputBackend = "DirectInput"
	a.cfg.LeftDIGUID = ""
	a.cfg.LeftID = 2
	app = a

	a.populateCombos()
	a.applyConfigToUI()
	a.uiReady = true
	a.syncConfigFromUI()
	if a.cfg.LeftDIGUID != "" || a.cfg.LeftID != -1 {
		t.Fatalf("explicit DirectInput mode should not keep WinMM-only LeftID: LeftDIGUID=%q LeftID=%d", a.cfg.LeftDIGUID, a.cfg.LeftID)
	}
}

func TestPanicBackoffRespectsStopChannel(t *testing.T) {
	stopCh := make(chan struct{})
	close(stopCh)
	start := time.Now()
	completed := panicBackoff(stopCh, 500*time.Millisecond)
	elapsed := time.Since(start)
	if completed {
		t.Fatal("panicBackoff returned true even though stopCh was closed")
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("panicBackoff blocked for %v despite closed stopCh", elapsed)
	}

	openCh := make(chan struct{})
	if !panicBackoff(openCh, 5*time.Millisecond) {
		t.Fatal("panicBackoff returned false on normal timer expiry")
	}
}

func TestRefreshWinMMDevicesQueuedAndReset(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	a := &appState{
		cfg:              defaultConfig(),
		controls:         make(map[int]uintptr),
		comboOptions:     make(map[int][]string),
		comboSelected:    make(map[int]int),
		deviceComboIDs:   make(map[int][]int),
		deviceComboGUIDs: make(map[int][]string),
		keyboardDown:     make(map[uint16]bool),
		stopCh:           make(chan struct{}),
	}
	a.cfg.InputBackend = "WinMM"
	app = a

	// Case 1: Real goroutine execution with hwnd==0 updates devices and resets pending flag.
	done1 := make(chan struct{})
	a.enumerateWinMM = func() []deviceInfo {
		defer close(done1)
		return []deviceInfo{{ID: 7, Name: "Virtual Stick"}}
	}
	a.refreshWinMMDevicesAsync("loaded")
	select {
	case <-done1:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for enumerateWinMM")
	}
	deadline := time.Now().Add(2 * time.Second)
	for a.devicesRefreshPending.Load() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if a.devicesRefreshPending.Load() {
		t.Fatal("devicesRefreshPending remained true after hwnd==0 completion")
	}
	a.devicesMu.RLock()
	gotCount := len(a.devices)
	a.devicesMu.RUnlock()
	if gotCount != 1 {
		t.Fatalf("expected 1 enumerated device, got %d", gotCount)
	}

	// Case 2: Panic inside enumerateWinMM is recovered, clears pending AND queued, and posts status.
	block := make(chan struct{})
	started := make(chan struct{})
	a.enumerateWinMM = func() []deviceInfo {
		close(started)
		<-block
		panic("simulated helper failure")
	}
	a.refreshWinMMDevicesAsync("first")
	<-started
	// Queue an overlapping refresh while first is in flight.
	a.refreshWinMMDevicesAsync("second queued")
	if !a.devicesRefreshQueued.Load() {
		t.Fatal("overlapping refreshWinMMDevicesAsync did not set devicesRefreshQueued")
	}
	close(block)
	deadline = time.Now().Add(2 * time.Second)
	for a.devicesRefreshPending.Load() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if a.devicesRefreshPending.Load() {
		t.Fatal("devicesRefreshPending remained true after panic recovery")
	}
	if a.devicesRefreshQueued.Load() {
		t.Fatal("devicesRefreshQueued was not cleared after panic recovery")
	}
	a.pendingMu.Lock()
	var sawRecovery bool
	for _, s := range a.statusQueue {
		if strings.Contains(s, "recovered from error") {
			sawRecovery = true
		}
	}
	a.statusQueue = nil
	a.pendingMu.Unlock()
	if !sawRecovery {
		t.Fatal("expected panic recovery status message in statusQueue")
	}

	// Case 3: Overlapping refresh in WinMM mode queues a rerun that onDevicesRefreshed starts.
	rerunCalled := make(chan struct{}, 1)
	a.enumerateWinMM = func() []deviceInfo {
		select {
		case rerunCalled <- struct{}{}:
		default:
		}
		return []deviceInfo{{ID: 8, Name: "Hotplugged Stick"}}
	}
	a.devicesRefreshPending.Store(true)
	a.refreshWinMMDevicesAsync("second refresh done")
	if !a.devicesRefreshQueued.Load() {
		t.Fatal("overlapping refreshWinMMDevicesAsync did not set devicesRefreshQueued")
	}
	a.onDevicesRefreshed()
	select {
	case <-rerunCalled:
	case <-time.After(2 * time.Second):
		t.Fatal("onDevicesRefreshed did not launch queued WinMM rerun")
	}
	deadline = time.Now().Add(2 * time.Second)
	for a.devicesRefreshPending.Load() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if a.devicesRefreshPending.Load() || a.devicesRefreshQueued.Load() {
		t.Fatalf("refresh flags not cleared after rerun: pending=%v queued=%v", a.devicesRefreshPending.Load(), a.devicesRefreshQueued.Load())
	}

	// Case 4: Switching away from WinMM preserves non-empty status message and clears flags.
	a.cfg.InputBackend = "Auto"
	a.pendingMu.Lock()
	a.devicesStatusMsg = "preserved notice"
	a.devicesRefreshPending.Store(true)
	a.devicesRefreshQueued.Store(true)
	a.statusQueue = nil
	a.pendingMu.Unlock()
	a.onDevicesRefreshed()
	if a.devicesRefreshPending.Load() || a.devicesRefreshQueued.Load() {
		t.Fatal("onDevicesRefreshed did not clear flags when backend != WinMM")
	}
	a.pendingMu.Lock()
	gotStatuses := append([]string(nil), a.statusQueue...)
	a.pendingMu.Unlock()
	if len(gotStatuses) != 1 || gotStatuses[0] != "preserved notice" {
		t.Fatalf("expected preserved status message when backend != WinMM, got %v", gotStatuses)
	}
}

func TestSwitchProfileWhileRefreshPendingPreservesWinMMIDs(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	a := &appState{
		cfg:              defaultConfig(),
		uiReady:          true,
		controls:         make(map[int]uintptr),
		comboOptions:     make(map[int][]string),
		comboSelected:    make(map[int]int),
		deviceComboIDs:   make(map[int][]int),
		deviceComboGUIDs: make(map[int][]string),
		keyboardDown:     make(map[uint16]bool),
		stopCh:           make(chan struct{}),
	}
	a.cfg.InputBackend = "WinMM"
	a.cfg.LeftID = 5
	a.cfg.RightID = 6
	a.profiles = defaultProfileCollection(a.cfg)
	slot2 := defaultConfig()
	slot2.InputBackend = "Auto"
	a.profiles.Slots[1] = &slot2
	a.comboSelected[idInputBackend] = 2 // WinMM
	// Pending refresh with empty/stale combo maps must not wipe slot 1's WinMM IDs during switchProfile.
	a.devicesRefreshPending.Store(true)
	app = a

	a.switchProfile(2)
	a.profilesMu.Lock()
	savedSlot1 := a.profiles.Slots[0]
	a.profilesMu.Unlock()
	if savedSlot1 == nil || savedSlot1.LeftID != 5 || savedSlot1.RightID != 6 {
		t.Fatalf("switchProfile while refresh pending clobbered slot 1 WinMM IDs: %+v", savedSlot1)
	}
}

func TestSwitchToWinMMSlotWhileRefreshPendingQueuesRerun(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	a := &appState{
		cfg:              defaultConfig(),
		uiReady:          true,
		controls:         make(map[int]uintptr),
		comboOptions:     make(map[int][]string),
		comboSelected:    make(map[int]int),
		deviceComboIDs:   make(map[int][]int),
		deviceComboGUIDs: make(map[int][]string),
		keyboardDown:     make(map[uint16]bool),
		stopCh:           make(chan struct{}),
		enumerateWinMM:   func() []deviceInfo { return nil },
	}
	a.cfg.InputBackend = "Auto"
	a.profiles = defaultProfileCollection(a.cfg)
	slot2 := defaultConfig()
	slot2.InputBackend = "WinMM"
	slot2.LeftID = 9
	slot2.RightID = 10
	a.profiles.Slots[1] = &slot2
	// Simulate an already-pending WinMM refresh when switching from Auto -> WinMM slot.
	a.devicesRefreshPending.Store(true)
	app = a

	a.switchProfile(2)
	if !a.devicesRefreshQueued.Load() {
		t.Fatal("switching into a WinMM profile while refresh is pending did not queue a follow-up refresh")
	}
	a.syncConfigFromUI()
	if a.cfg.LeftID != 9 || a.cfg.RightID != 10 {
		t.Fatalf("target WinMM slot device IDs were clobbered while refresh pending: L=%d R=%d", a.cfg.LeftID, a.cfg.RightID)
	}
}

func TestDisconnectedDirectInputDevicePreservedAndSingleSyntheticEntry(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	for _, backend := range []string{"Auto", "DirectInput"} {
		t.Run(backend, func(t *testing.T) {
			a := &appState{
				cfg:              defaultConfig(),
				controls:         make(map[int]uintptr),
				comboOptions:     make(map[int][]string),
				comboSelected:    make(map[int]int),
				deviceComboIDs:   make(map[int][]int),
				deviceComboGUIDs: make(map[int][]string),
				keyboardDown:     make(map[uint16]bool),
				stopCh:           make(chan struct{}),
			}
			a.cfg.InputBackend = backend
			a.cfg.LeftDIGUID = "{11111111-2222-3333-4444-555555555555}"
			a.cfg.LeftID = 4
			a.cfg.RightDIGUID = "{66666666-7777-8888-9999-AAAAAAAAAAAA}"
			a.cfg.RightID = 5
			app = a

			// Repeated applyConfigToUI must create only a single synthetic disconnected entry per combo,
			// with distinct GUID-tail labels for different disconnected devices.
			a.populateCombos()
			a.applyConfigToUI()
			a.applyConfigToUI()
			if got := len(a.deviceComboGUIDs[idLeftDevice]); got != 2 {
				t.Fatalf("expected 2 entries (None + 1 Disconnected), got %d: %v", got, a.comboOptions[idLeftDevice])
			}
			leftLabel := a.comboOptions[idLeftDevice][1]
			rightLabel := a.comboOptions[idRightDevice][1]
			if leftLabel == rightLabel || !strings.Contains(leftLabel, "55555555") || !strings.Contains(rightLabel, "AAAAAAAA") {
				t.Fatalf("expected distinct GUID-tail labels for disconnected devices, got left=%q right=%q", leftLabel, rightLabel)
			}
			a.uiReady = true
			a.syncConfigFromUI()
			if a.cfg.LeftDIGUID != "{11111111-2222-3333-4444-555555555555}" || a.cfg.RightDIGUID != "{66666666-7777-8888-9999-AAAAAAAAAAAA}" {
				t.Fatalf("unplugged DirectInput GUIDs were wiped in %s mode: left=%q right=%q", backend, a.cfg.LeftDIGUID, a.cfg.RightDIGUID)
			}
			if backend == "Auto" && (a.cfg.LeftID != 4 || a.cfg.RightID != 5) {
				t.Fatalf("Auto mode lost paired WinMM fallback IDs for unplugged DI GUIDs: left=%d right=%d", a.cfg.LeftID, a.cfg.RightID)
			}

			// Selecting index 0 ("None") must still genuinely unassign.
			comboSetIndex(idLeftDevice, 0)
			a.syncConfigFromUI()
			if a.cfg.LeftDIGUID != "" || a.cfg.LeftID != -1 {
				t.Fatalf("selecting None did not unassign in %s mode: GUID=%q ID=%d", backend, a.cfg.LeftDIGUID, a.cfg.LeftID)
			}
		})
	}
}

func TestDisconnectedWinMMDevicePreservedAndNoneUnassign(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	a := &appState{
		cfg:              defaultConfig(),
		controls:         make(map[int]uintptr),
		comboOptions:     make(map[int][]string),
		comboSelected:    make(map[int]int),
		deviceComboIDs:   make(map[int][]int),
		deviceComboGUIDs: make(map[int][]string),
		keyboardDown:     make(map[uint16]bool),
		stopCh:           make(chan struct{}),
	}
	a.cfg.InputBackend = "WinMM"
	a.cfg.LeftID = 7
	app = a

	// Repeated applyConfigToUI must create only one synthetic "Disconnected [WinMM ID 7]" entry.
	a.populateCombos()
	a.applyConfigToUI()
	a.applyConfigToUI()
	if got := len(a.deviceComboIDs[idLeftDevice]); got != 2 {
		t.Fatalf("expected 2 entries (None + 1 Disconnected WinMM), got %d: %v", got, a.comboOptions[idLeftDevice])
	}
	a.uiReady = true
	a.syncConfigFromUI()
	if a.cfg.LeftID != 7 {
		t.Fatalf("unplugged WinMM device ID was wiped by syncConfigFromUI: got %d, want 7", a.cfg.LeftID)
	}

	// Selecting index 0 ("None") must unassign cleanly to -1.
	comboSetIndex(idLeftDevice, 0)
	a.syncConfigFromUI()
	if a.cfg.LeftID != -1 {
		t.Fatalf("selecting None in WinMM mode did not unassign LeftID: got %d, want -1", a.cfg.LeftID)
	}
}

func TestWheelAndAuxiliaryAutoFallbackAndNoneUnassign(t *testing.T) {
	prev := app
	defer func() { app = prev }()

	a := &appState{
		cfg:              defaultConfig(),
		controls:         make(map[int]uintptr),
		comboOptions:     make(map[int][]string),
		comboSelected:    make(map[int]int),
		deviceComboIDs:   make(map[int][]int),
		deviceComboGUIDs: make(map[int][]string),
		keyboardDown:     make(map[uint16]bool),
		stopCh:           make(chan struct{}),
	}
	a.cfg.InputBackend = "Auto"
	a.cfg.ControlMode = "WHEEL"
	a.cfg.DrivingWheel.Wheel.DIGUID = ""
	a.cfg.DrivingWheel.Wheel.DeviceID = 1
	a.cfg.DrivingWheel.Pedal1.DIGUID = ""
	a.cfg.DrivingWheel.Pedal1.DeviceID = 2
	a.cfg.TwistLeft.DIGUID = ""
	a.cfg.TwistLeft.DeviceID = 3
	a.cfg.TwistRight.DIGUID = ""
	a.cfg.TwistRight.DeviceID = 4
	app = a

	a.populateCombos()
	a.applyConfigToUI()
	a.uiReady = true
	a.syncConfigFromUI()

	if a.cfg.DrivingWheel.Wheel.DeviceID != 1 || a.cfg.DrivingWheel.Pedal1.DeviceID != 2 ||
		a.cfg.TwistLeft.DeviceID != 3 || a.cfg.TwistRight.DeviceID != 4 {
		t.Fatalf("Auto WinMM fallback lost on wheel/aux axes: wheel=%d pedal1=%d twistL=%d twistR=%d",
			a.cfg.DrivingWheel.Wheel.DeviceID, a.cfg.DrivingWheel.Pedal1.DeviceID,
			a.cfg.TwistLeft.DeviceID, a.cfg.TwistRight.DeviceID)
	}

	// Selecting None unassigns each of them cleanly.
	comboSetIndex(idWheelDevice, 0)
	comboSetIndex(idWheelPedal1Device, 0)
	comboSetIndex(idTwistLeftDevice, 0)
	comboSetIndex(idTwistRightDevice, 0)
	a.syncConfigFromUI()
	if a.cfg.DrivingWheel.Wheel.DeviceID != -1 || a.cfg.DrivingWheel.Pedal1.DeviceID != -1 ||
		a.cfg.TwistLeft.DeviceID != -1 || a.cfg.TwistRight.DeviceID != -1 {
		t.Fatalf("selecting None failed to unassign wheel/aux axes: wheel=%d pedal1=%d twistL=%d twistR=%d",
			a.cfg.DrivingWheel.Wheel.DeviceID, a.cfg.DrivingWheel.Pedal1.DeviceID,
			a.cfg.TwistLeft.DeviceID, a.cfg.TwistRight.DeviceID)
	}

	// Explicit DirectInput mode clears WinMM-only fallback IDs when GUID is empty.
	a.cfg.InputBackend = "DirectInput"
	a.cfg.DrivingWheel.Wheel.DeviceID = 1
	a.cfg.TwistLeft.DeviceID = 3
	a.populateCombos()
	a.applyConfigToUI()
	a.syncConfigFromUI()
	if a.cfg.DrivingWheel.Wheel.DeviceID != -1 || a.cfg.TwistLeft.DeviceID != -1 {
		t.Fatalf("explicit DirectInput mode kept WinMM-only wheel/aux IDs: wheel=%d twistL=%d",
			a.cfg.DrivingWheel.Wheel.DeviceID, a.cfg.TwistLeft.DeviceID)
	}
}

func TestLoadConfigClampsDeadzones(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("LOCALAPPDATA", tmp)

	raw := `{
		"deadzone": 55,
		"camera_deadzone": -8,
		"twist_left": {"deadzone": -5, "camera_deadzone": 90},
		"twist_right": {"deadzone": 60, "camera_deadzone": -3}
	}`
	if err := atomicWriteFile(configPath(), []byte(raw)); err != nil {
		t.Fatal(err)
	}
	c := defaultConfig()
	loadConfig(&c)
	if c.Deadzone != 40 || c.CameraDeadzone != 0 ||
		c.TwistLeft.Deadzone != 0 || c.TwistLeft.CameraDeadzone != 40 ||
		c.TwistRight.Deadzone != 40 || c.TwistRight.CameraDeadzone != 0 {
		t.Fatalf("deadzones were not clamped to [0,40]: dz=%d camDz=%d twistL=(%d,%d) twistR=(%d,%d)",
			c.Deadzone, c.CameraDeadzone,
			c.TwistLeft.Deadzone, c.TwistLeft.CameraDeadzone,
			c.TwistRight.Deadzone, c.TwistRight.CameraDeadzone)
	}
	if clampDeadzone(-1) != 0 || clampDeadzone(0) != 0 || clampDeadzone(17) != 17 || clampDeadzone(40) != 40 || clampDeadzone(41) != 40 {
		t.Fatal("clampDeadzone boundary behavior mismatch")
	}

	// Also exercise the raw-map fallback decode path in loadConfig (triggered when a
	// non-deadzone field has an unexpected type so typed json.Unmarshal returns an error).
	rawFallback := `{
		"left_id": "invalid-type-forces-raw-fallback",
		"camera_deadzone": 77,
		"twist_left": {"deadzone": 65, "camera_deadzone": -9}
	}`
	if err := atomicWriteFile(configPath(), []byte(rawFallback)); err != nil {
		t.Fatal(err)
	}
	c2 := defaultConfig()
	loadConfig(&c2)
	if c2.CameraDeadzone != 40 || c2.TwistLeft.Deadzone != 40 || c2.TwistLeft.CameraDeadzone != 0 {
		t.Fatalf("raw-fallback loadConfig did not clamp deadzones to [0,40]: camDz=%d twistL=(%d,%d)",
			c2.CameraDeadzone, c2.TwistLeft.Deadzone, c2.TwistLeft.CameraDeadzone)
	}
}
