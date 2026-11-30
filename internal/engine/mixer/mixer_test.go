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
}
