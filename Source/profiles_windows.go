//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Profile slots are independent complete configuration snapshots. The active
// profile also remains in hosas_config.json for older releases and safe updates.
const profileCount = 5

type profileCollection struct {
	Version      int                   `json:"version"`
	Active       int                   `json:"active"` // 1..5, unlike zero-based UI offsets
	Slots        [profileCount]*config `json:"slots"`
	CycleEnabled []bool                `json:"cycle_enabled,omitempty"` // global, not per-profile settings
	CycleBinding *binding              `json:"cycle_binding,omitempty"` // global hardware assignment
}

func cloneProfileConfig(src config) config {
	dst := src
	if src.Bindings != nil {
		dst.Bindings = make(map[string]binding, len(src.Bindings))
		for k, b := range src.Bindings {
			dst.Bindings[k] = b
		}
	}
	if src.Tuning != nil {
		dst.Tuning = cloneAxisProfiles(src.Tuning)
		// The tuning map contains optional pointer-valued weighting fields.
		// Copy those too so profile edits can never affect another slot.
		for key, value := range dst.Tuning {
			for _, field := range []**int{&value.Weighting, &value.Stage1Weight, &value.Stage2Weight} {
				if *field != nil {
					copyValue := **field
					*field = &copyValue
				}
			}
			dst.Tuning[key] = value
		}
	}
	return dst
}

func profilesFilePath() string {
	return filepath.Join(filepath.Dir(configPath()), "hosas_profiles.json")
}

// Only profile 1 is initialized from legacy settings. Untouched slots are
// initialized from the active setup on first use, then become independent.
func defaultProfileCollection(current config) profileCollection {
	p := profileCollection{Version: 1, Active: 1, CycleEnabled: []bool{true, true, true, true, true}}
	first := cloneProfileConfig(current)
	p.Slots[0] = &first
	return p
}

func readProfileCollection(data []byte) (profileCollection, error) {
	var p profileCollection
	if err := json.Unmarshal(data, &p); err != nil {
		return p, err
	}
	if p.Version != 1 || p.Active < 1 || p.Active > profileCount || p.Slots[p.Active-1] == nil {
		return profileCollection{}, fmt.Errorf("invalid profile version, active slot or contents")
	}
	// Existing v2.2.1 JSON has neither cycling field. All five profiles
	// remain included on upgrade until a user changes the checkboxes.
	if p.CycleEnabled == nil {
		p.CycleEnabled = []bool{true, true, true, true, true}
	}
	if len(p.CycleEnabled) != profileCount {
		return profileCollection{}, fmt.Errorf("invalid cycle-enabled profile count")
	}
	if p.CycleBinding != nil {
		if p.CycleBinding.Kind != "button" && p.CycleBinding.Kind != "pov" {
			return profileCollection{}, fmt.Errorf("invalid cycle binding kind")
		}
	}
	for i, slot := range p.Slots {
		if slot != nil {
			copied := cloneProfileConfig(*slot)
			if copied.Bindings == nil {
				copied.Bindings = make(map[string]binding)
			}
			initAxisProfiles(&copied)
			p.Slots[i] = &copied
		}
	}
	return p, nil
}

// atomicWriteFile writes data to a unique temporary file in the destination
// directory, flushes it to disk, and atomically replaces path via os.Rename.
// Go's os.Rename on Windows calls MoveFileExW with MOVEFILE_REPLACE_EXISTING,
// so the destination does not need to be deleted first.
func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	// Retry os.Rename briefly to survive transient Windows Defender/indexer file locks.
	for attempt := 0; attempt < 3; attempt++ {
		err = os.Rename(tmp, path)
		if err == nil {
			cleanup = false
			return nil
		}
		time.Sleep(15 * time.Millisecond)
	}
	return err
}

func corruptBackupPath(path string) string {
	base := path + ".corrupt"
	if _, err := os.Stat(base); os.IsNotExist(err) {
		return base
	}
	return fmt.Sprintf("%s.%s.corrupt", path, time.Now().Format("20060102-150405.000000000"))
}

func (a *appState) setProfileSaveDisabled(disabled bool, reason string) {
	a.profilesMu.Lock()
	a.profileSaveDisabled = disabled
	a.profileSaveDisableReason = reason
	a.profileSaveWarned = false
	a.profilesMu.Unlock()
}

func (a *appState) profilesDisabledReason() (bool, string) {
	a.profilesMu.Lock()
	defer a.profilesMu.Unlock()
	return a.profileSaveDisabled, a.profileSaveDisableReason
}

func (a *appState) loadProfiles() error {
	p := defaultProfileCollection(a.cfg)
	path := profilesFilePath()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			a.profilesMu.Lock()
			a.profiles = p
			a.profileSaveDisabled = false
			a.profileSaveDisableReason = ""
			a.profileSaveWarned = false
			a.profilesMu.Unlock()
			return nil
		}
		a.profilesMu.Lock()
		a.profiles = p
		a.profileSaveDisabled = true // An unreadable file must not be silently overwritten.
		a.profileSaveDisableReason = "Profile file could not be read; leaving hosas_profiles.json untouched."
		a.profileSaveWarned = false
		a.profilesMu.Unlock()
		return err
	}
	// If the file is valid JSON from a newer schema version (Version > 1), preserve
	// it untouched and disable overwriting so a downgrade cannot destroy future slots.
	var header struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(data, &header) == nil && header.Version > 1 {
		msg := fmt.Sprintf("Profiles file uses newer version v%d and was left untouched; active settings still save to hosas_config.json.", header.Version)
		a.profilesMu.Lock()
		a.profiles = p
		a.profileSaveDisabled = true
		a.profileSaveDisableReason = msg
		a.profileSaveWarned = false
		a.profilesMu.Unlock()
		return fmt.Errorf("%s", msg)
	}
	loaded, err := readProfileCollection(data)
	if err != nil {
		// Quarantine the corrupt file to a non-clobbering .corrupt backup so the
		// original bytes are preserved and the user can recover without disabling saves.
		backupPath := corruptBackupPath(path)
		if backupErr := atomicWriteFile(backupPath, data); backupErr != nil {
			a.profilesMu.Lock()
			a.profiles = p
			a.profileSaveDisabled = true
			a.profileSaveDisableReason = "Profile data is invalid and backup failed; leaving hosas_profiles.json untouched."
			a.profileSaveWarned = false
			a.profilesMu.Unlock()
			return fmt.Errorf("profile data invalid and backup failed; profiles file left untouched: %w", err)
		}
		a.profilesMu.Lock()
		a.profiles = p
		a.profileSaveDisabled = false
		a.profileSaveDisableReason = ""
		a.profileSaveWarned = false
		a.profilesMu.Unlock()
		return fmt.Errorf("profile data invalid (backed up to %s); reset to active settings: %w", filepath.Base(backupPath), err)
	}
	a.profilesMu.Lock()
	a.profiles = loaded
	a.profileSaveDisabled = false
	a.profileSaveDisableReason = ""
	a.profileSaveWarned = false
	a.profilesMu.Unlock()
	a.cfg = cloneProfileConfig(*loaded.Slots[loaded.Active-1])
	return nil
}

func (a *appState) marshalProfilesLocked(active config) ([]byte, bool, error) {
	if a.profileSaveDisabled {
		shouldWarn := !a.profileSaveWarned
		a.profileSaveWarned = true
		reason := a.profileSaveDisableReason
		if reason == "" {
			reason = "profile file could not be read; not overwriting it"
		}
		return nil, shouldWarn, fmt.Errorf("%s", reason)
	}
	p := &a.profiles
	if p.Active < 1 || p.Active > profileCount {
		return nil, true, fmt.Errorf("invalid active profile")
	}
	copyOfCurrent := cloneProfileConfig(active)
	p.Slots[p.Active-1] = &copyOfCurrent
	p.Version = 1
	data, err := json.MarshalIndent(p, "", "  ")
	return data, err != nil, err
}

func (a *appState) activeProfileNumber() int {
	a.profilesMu.Lock()
	defer a.profilesMu.Unlock()
	return a.profiles.Active
}

func (a *appState) refreshProfileButtons() {
	active := a.activeProfileNumber()
	for i := 0; i < profileCount; i++ {
		if h := a.controls[idProfileFirst+i]; h != 0 {
			setChecked(h, active == i+1)
		}
		if h := a.controls[idProfileIncludeFirst+i]; h != 0 {
			setChecked(h, a.profileIncluded(i))
		}
	}
}

// Both the UI and global learned cycle button switch safely in place: stop
// publishing input during the transition, neutralize the existing ViGEm
// target, and restart mapping with the newly selected profile. The virtual
// Xbox target is NOT removed, so the game keeps the same XInput connection.
func (a *appState) switchProfile(number int) {
	if number < 1 || number > profileCount || number == a.activeProfileNumber() {
		a.refreshProfileButtons()
		return
	}
	if a.mappingStarting.Load() {
		a.refreshProfileButtons()
		a.postStatus("Wait until Xbox controller initialization completes before changing profiles.")
		return
	}
	if disabled, reason := a.profilesDisabledReason(); disabled {
		a.refreshProfileButtons()
		if reason == "" {
			reason = "Profile switching is unavailable until the profiles file issue is resolved."
		}
		a.postStatus(reason)
		return
	}
	wasActive := a.mappingActive.Load() && a.xboxReady.Load()
	// Prevent another tick from outputting a stale report after we send neutral.
	a.mappingActive.Store(false)
	a.profileSwitchMu.Lock()
	if wasActive {
		_ = a.xbox.Update(xusbReport{})
	}
	a.releaseAllKeyboardOutputs()
	a.walkingActive.Store(false)
	a.tuningDirty = false
	a.editSaveDirty = false
	a.syncConfigFromUI()

	a.cfgMu.Lock()
	current := cloneProfileConfig(a.cfg)
	a.profilesMu.Lock()
	// Snapshot the outgoing slot in memory before switching so no disk fsync runs
	// while profileSwitchMu is held; a single saveConfig() persists both slots below.
	if a.profiles.Active >= 1 && a.profiles.Active <= profileCount {
		oldCopy := cloneProfileConfig(current)
		a.profiles.Slots[a.profiles.Active-1] = &oldCopy
	}
	target := a.profiles.Slots[number-1]
	var next config
	firstUse := target == nil
	if firstUse {
		next = cloneProfileConfig(current)
	} else {
		next = cloneProfileConfig(*target)
	}
	a.profiles.Active = number
	newSlot := cloneProfileConfig(next)
	a.profiles.Slots[number-1] = &newSlot
	a.cfg = next
	a.profilesMu.Unlock()
	a.cfgMu.Unlock()
	a.applyingProfile = true
	if normalizeInputBackend(next.InputBackend) == "WinMM" {
		a.refreshWinMMDevicesAsync("")
	} else {
		_ = a.di.Restart(a.hwnd)
	}
	a.populateCombos()
	a.applyConfigToUI()
	a.updateBindingLabels()
	if a.tuning != nil {
		a.tuning.draft = cloneAxisProfiles(next.Tuning)
		a.tuning.entries = nil // Force reloading slider values even for the same mode.
	}
	a.applyingProfile = false
	a.updateContextVisibility()
	a.refreshProfileButtons()
	if wasActive {
		a.mappingActive.Store(true)
	}
	a.profileSwitchMu.Unlock()

	if wasActive {
		a.refreshXboxUI()
	}
	// Persist both the outgoing slot snapshot and the newly active profile outside
	// profileSwitchMu so disk fsync never stalls real-time controller polling.
	saveConfig()
	if firstUse {
		a.postStatus(fmt.Sprintf("Profile %d created from the previous profile. Changes now save to this slot independently.", number))
	} else {
		if wasActive {
			a.postStatus(fmt.Sprintf("Profile %d loaded seamlessly. Control mode: %s. Walking Mode reset OFF.", number, next.ControlMode))
		} else {
			a.postStatus(fmt.Sprintf("Profile %d loaded. Control mode: %s. Start Xbox Controller when ready.", number, next.ControlMode))
		}
	}
}

// Global cycling settings intentionally live outside config and are never
// copied from one profile to another.
func (a *appState) cycleSettings() (binding, bool, int) {
	a.profilesMu.Lock()
	defer a.profilesMu.Unlock()
	p := &a.profiles
	if p.CycleBinding == nil || a.profileSaveDisabled {
		return binding{}, false, 0
	}
	// Next enabled slot after current; wrap to the first enabled slot.
	for step := 1; step <= profileCount; step++ {
		n := (p.Active - 1 + step) % profileCount
		if n < len(p.CycleEnabled) && p.CycleEnabled[n] {
			return *p.CycleBinding, true, n + 1
		}
	}
	return *p.CycleBinding, true, 0
}

func (a *appState) profileIncluded(i int) bool {
	a.profilesMu.Lock()
	defer a.profilesMu.Unlock()
	return i >= 0 && i < len(a.profiles.CycleEnabled) && a.profiles.CycleEnabled[i]
}

func (a *appState) updateProfileIncluded(i int, included bool) {
	if disabled, reason := a.profilesDisabledReason(); disabled {
		a.refreshProfileButtons()
		if reason != "" {
			a.postStatus(reason)
		}
		return
	}
	a.profilesMu.Lock()
	if i >= 0 && i < len(a.profiles.CycleEnabled) {
		a.profiles.CycleEnabled[i] = included
	}
	a.profilesMu.Unlock()
	saveConfig()
	a.refreshProfileButtons()
}

func (a *appState) updateCycleBinding(b *binding) {
	if disabled, reason := a.profilesDisabledReason(); disabled {
		if reason != "" {
			a.postStatus(reason)
		}
		return
	}
	a.profilesMu.Lock()
	if b == nil {
		a.profiles.CycleBinding = nil
	} else {
		v := *b
		a.profiles.CycleBinding = &v
	}
	a.profilesMu.Unlock()
	saveConfig()
	a.updateBindingLabels()
}

func (a *appState) refreshCycleBindingLabel() {
	a.profilesMu.Lock()
	b := a.profiles.CycleBinding
	var assigned binding
	if b != nil {
		assigned = *b
	}
	a.profilesMu.Unlock()
	label := "Not assigned"
	if b != nil {
		label = bindingDisplay(assigned)
	}
	if h := a.controls[idCycleLabel]; h != 0 {
		setText(h, label)
	}
}
