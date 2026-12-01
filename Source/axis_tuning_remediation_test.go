package main

import (
	"fmt"
	"math"
	"testing"
)

func TestTwoStageMidpointVisualFractionAccountsForDeadzone(t *testing.T) {
	// With Deadzone=0, midpoint 50% and FullOutput=100% -> 0.50.
	p0 := defaultAxisTune(0)
	p0.TwoStage = true
	p0.Midpoint = 50
	p0.FullOutput = 100
	if got := twoStageMidpointVisualFraction(p0); math.Abs(got-0.50) > 1e-9 {
		t.Fatalf("dz=0 midpoint fraction got %.6f want 0.50", got)
	}

	// With Deadzone=20%, FullOutput=80%, Midpoint=50%:
	// Active travel after deadzone starts at 0.20, span is 0.80.
	// Full output is reached at 0.20 + 0.80*0.80 = 0.84.
	// Midpoint (50% of active span) is at 0.20 + 0.80*0.80*0.50 = 0.52.
	p := defaultAxisTune(20)
	p.TwoStage = true
	p.FullOutput = 80
	p.Midpoint = 50
	p.Stage1Curve = 2.0
	p.Stage2Curve = 0.5
	cut := twoStageMidpointVisualFraction(p)
	if math.Abs(cut-0.52) > 1e-9 {
		t.Fatalf("dz=20 full=80 mid=50 cut got %.6f want 0.52", cut)
	}
	// Evaluating tunedOneWay at the computed visual cut MUST hit the midpoint Y (0.50).
	outAtCut := tunedOneWay(cut, p)
	if math.Abs(outAtCut-0.50) > 1e-6 {
		t.Fatalf("tunedOneWay at visual midpoint cut=%.6f produced %.6f, want 0.50", cut, outAtCut)
	}

	// Custom midpoint X=30, Y=70 with Deadzone=10%, FullOutput=100%:
	// cut = 0.10 + 0.90*1.0*0.30 = 0.37, output at cut = 0.70.
	pc := defaultAxisTune(10)
	pc.TwoStage = true
	pc.CustomMidpoint = true
	pc.MidpointX = 30
	pc.MidpointY = 70
	pc.Stage1Curve = 1.5
	pc.Stage2Curve = 0.7
	cutC := twoStageMidpointVisualFraction(pc)
	if math.Abs(cutC-0.37) > 1e-9 {
		t.Fatalf("custom midpoint cut got %.6f want 0.37", cutC)
	}
	if outC := tunedOneWay(cutC, pc); math.Abs(outC-0.70) > 1e-6 {
		t.Fatalf("tunedOneWay at custom visual cut=%.6f produced %.6f, want 0.70", cutC, outC)
	}
}

func TestDefaultDeadzoneForWheelAndStickProfiles(t *testing.T) {
	for _, key := range []string{
		profileHOSASLeft, profileHOSASRight, profileHOTASX, profileHOTASY,
		profilePedal, profileTwistLeft, profileTwistRight,
		profileWheelSteering, profileWheelPedal1, profileWheelPedal2,
		profileWheelPedal3, profileWheelHandbrake,
	} {
		if got := defaultDeadzoneForProfile(key); got != 6 {
			t.Errorf("defaultDeadzoneForProfile(%q) = %d, want 6", key, got)
		}
	}
	for _, key := range []string{profileHOSASThrust, profileHOSASSteer, profileHOTASThrottle} {
		if got := defaultDeadzoneForProfile(key); got != 0 {
			t.Errorf("defaultDeadzoneForProfile(%q) = %d, want 0", key, got)
		}
	}
}

func TestCurveMathNaNInfAndSingularitySafety(t *testing.T) {
	p := defaultAxisTune(6)
	p.TwoStage = true
	p.Stage1Curve = 0.2
	p.Stage2Curve = 3.0

	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if got := tunedOneWay(bad, p); math.IsNaN(got) || math.IsInf(got, 0) {
			t.Fatalf("tunedOneWay(%v) returned non-finite %v", bad, got)
		}
		if got := tunedCentered(bad, p); math.IsNaN(got) || math.IsInf(got, 0) {
			t.Fatalf("tunedCentered(%v) returned non-finite %v", bad, got)
		}
		if got := tunedValueAfterDeadzone(bad, p); math.IsNaN(got) || math.IsInf(got, 0) {
			t.Fatalf("tunedValueAfterDeadzone(%v) returned non-finite %v", bad, got)
		}
	}

	// Endpoint derivative singularities (0^(power-1) with power < 1, and (1-1)^(1/power-1) with power > 1).
	for _, tc := range []struct{ x, pow, w float64 }{
		{0, 0.2, 0.5},
		{1, 3.0, 0.5},
		{0.5, 0, 0.5},
		{math.NaN(), 1.5, 0.5},
	} {
		d := weightedArcDerivative(tc.x, tc.pow, tc.w)
		if math.IsNaN(d) || math.IsInf(d, 0) {
			t.Fatalf("weightedArcDerivative(%v,%v,%v) = %v, want finite", tc.x, tc.pow, tc.w, d)
		}
	}

	// curveHermite with degenerate x0 == x1 must not produce NaN.
	if got := curveHermite(50, 50, 25, 50, 25, 1, 1); math.IsNaN(got) || math.IsInf(got, 0) {
		t.Fatalf("curveHermite degenerate returned %v", got)
	}
}

func TestCleanZeroEliminatesNegativeZeroFormatting(t *testing.T) {
	negZero := math.Copysign(0, -1)
	if s := fmt.Sprintf("%.0f%%", cleanZero(negZero)); s != "0%" {
		t.Fatalf("cleanZero(-0.0) formatted as %q, want \"0%%\"", s)
	}
	if s := fmt.Sprintf("%.0f%%", cleanZero(math.Round(-0.3))); s != "0%" {
		t.Fatalf("cleanZero(math.Round(-0.3)) formatted as %q, want \"0%%\"", s)
	}
	if got := cleanZero(math.NaN()); got != 0 {
		t.Fatalf("cleanZero(NaN) = %v, want 0", got)
	}
}

func TestDeadzoneClampsNegativeAndAbove40(t *testing.T) {
	pNeg := checkedAxisTune(axisTuneProfile{Deadzone: -1, Curve: 1, FullOutput: 100})
	if pNeg.Deadzone != 0 {
		t.Fatalf("Deadzone -1 got %d, want clamped 0", pNeg.Deadzone)
	}
	pNegBig := checkedAxisTune(axisTuneProfile{Deadzone: -50, Curve: 1, FullOutput: 100})
	if pNegBig.Deadzone != 0 {
		t.Fatalf("Deadzone -50 got %d, want clamped 0", pNegBig.Deadzone)
	}
	p := checkedAxisTune(axisTuneProfile{Deadzone: 45, Curve: 1, FullOutput: 100})
	if p.Deadzone != 40 {
		t.Fatalf("Deadzone 45 got %d, want clamped 40", p.Deadzone)
	}
	pMax := checkedAxisTune(axisTuneProfile{Deadzone: 99, Curve: 1, FullOutput: 100})
	if pMax.Deadzone != 40 {
		t.Fatalf("Deadzone 99 got %d, want clamped 40", pMax.Deadzone)
	}
}
