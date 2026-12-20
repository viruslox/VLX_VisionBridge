package mixer

import (
	"slices"
	"testing"

	"github.com/user/VLX_VisionBridge/internal/models"
)

func TestBuildFilterComplex_PresetAndDynamicKeyframe(t *testing.T) {
	cfg := &models.Config{
		Input: models.InputSettings{
			Resolution: "1920x1080",
			Framerate:  30,
			ChromiumSource: models.ChromiumSource{
				Active: true,
			},
		},
		Output: models.OutputSettings{
			Resolution:   "1920x1080",
			FPS:          60,
			VideoBitrate: "8000k",
			VideoPreset:  "faster",
			AudioBitrate: "160k",
		},
	}

	args, _, _, _ := BuildFilterComplex(cfg)
	if !slices.Contains(args, "speed-preset=faster") {
		t.Errorf("expected speed-preset=faster in GStreamer args, got: %v", args)
	}
	if !slices.Contains(args, "key-int-max=120") {
		t.Errorf("expected key-int-max=120 for 60fps (2s GOP), got: %v", args)
	}

	// Default preset when empty should be "veryfast" and 30fps -> key-int-max=60
	cfgDefault := &models.Config{
		Input:  models.InputSettings{Resolution: "1920x1080"},
		Output: models.OutputSettings{FPS: 30},
	}
	argsDefault, _, _, _ := BuildFilterComplex(cfgDefault)
	if !slices.Contains(argsDefault, "speed-preset=veryfast") {
		t.Errorf("expected default speed-preset=veryfast, got: %v", argsDefault)
	}
	if !slices.Contains(argsDefault, "key-int-max=60") {
		t.Errorf("expected key-int-max=60 for 30fps, got: %v", argsDefault)
	}
	if !slices.Contains(argsDefault, "tune=zerolatency") {
		t.Errorf("expected default tune=zerolatency when video_tune is empty, got: %v", argsDefault)
	}
}

func TestBuildFilterComplex_VideoTuneProfiles(t *testing.T) {
	base := func(tune string) []string {
		cfg := &models.Config{
			Input: models.InputSettings{Resolution: "1920x1080"},
			Output: models.OutputSettings{
				Resolution:   "1920x1080",
				FPS:          30,
				VideoBitrate: "6000k",
				VideoPreset:  "faster",
				VideoTune:    tune,
			},
		}
		args, _, _, _ := BuildFilterComplex(cfg)
		return args
	}

	// 1. zerolatency
	zl := base("zerolatency")
	if !slices.Contains(zl, "tune=zerolatency") {
		t.Errorf("zerolatency profile must include tune=zerolatency: %v", zl)
	}
	if slices.Contains(zl, "bframes=2") || slices.Contains(zl, "option-string=rc-lookahead=20") {
		t.Errorf("zerolatency profile should not include broadcast lookahead/bframes args: %v", zl)
	}

	// 2. broadcast (MB-tree + lookahead, bframes=0 for PTS==DTS safety)
	bc := base("broadcast")
	if slices.Contains(bc, "tune=zerolatency") {
		t.Errorf("broadcast profile must omit tune=zerolatency: %v", bc)
	}
	for _, want := range []string{"speed-preset=faster", "bframes=0", "vbv-buf-capacity=1000", "option-string=rc-lookahead=20"} {
		if !slices.Contains(bc, want) {
			t.Errorf("broadcast profile missing %q in %v", want, bc)
		}
	}

	// 3. broadcast-bframes (OBS-style bframes=2)
	bf := base("broadcast-bframes")
	if slices.Contains(bf, "tune=zerolatency") {
		t.Errorf("broadcast-bframes profile must omit tune=zerolatency: %v", bf)
	}
	for _, want := range []string{"speed-preset=faster", "bframes=2", "vbv-buf-capacity=1000", "option-string=rc-lookahead=20"} {
		if !slices.Contains(bf, want) {
			t.Errorf("broadcast-bframes profile missing %q in %v", want, bf)
		}
	}

	// 4. validation helpers
	if v, ok := ValidVideoTune("BROADCAST"); !ok || v != "broadcast" {
		t.Errorf("expected ValidVideoTune(BROADCAST) = (broadcast, true), got (%q, %v)", v, ok)
	}
	if _, ok := ValidVideoTune("invalid_mode"); ok {
		t.Errorf("expected ValidVideoTune(invalid_mode) to fail")
	}
	if got := NormalizeVideoTune("unknown"); got != "zerolatency" {
		t.Errorf("expected NormalizeVideoTune(unknown) = zerolatency, got %q", got)
	}
}
