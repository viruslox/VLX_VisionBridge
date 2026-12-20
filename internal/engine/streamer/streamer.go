package streamer

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/user/VLX_VisionBridge/internal/models"
)

func IsValidDestination(dest string) bool {
	u, err := url.ParseRequestURI(dest)
	if err != nil {
		return false
	}

	if u.Host == "" {
		return false
	}

	if strings.ContainsAny(dest, "|\\\"'[]") {
		return false
	}

	// We now primarily accept simple local URLs like rtmp://127.0.0.1:1935/live/...
	scheme := strings.ToLower(u.Scheme)
	if scheme != "rtmp" && scheme != "rtmps" && scheme != "srt" {
		return false
	}
	return true
}

func BuildOutputArgs(cfg *models.Config) ([]string, error) {
	var args []string

	if len(cfg.Output.Destinations) == 0 {
		args = append(args, "vtee.", "!", "fakesink", "atee.", "!", "fakesink")
		return args, nil
	}

	for i, dest := range cfg.Output.Destinations {
		if !IsValidDestination(dest) {
			return nil, fmt.Errorf("invalid destination URL: %s", dest)
		}
		
		escaped := strings.ReplaceAll(dest, "\\", "\\\\")
		muxName := fmt.Sprintf("mux%d", i)

		if strings.HasPrefix(strings.ToLower(dest), "srt://") {
			args = append(args, "mpegtsmux", "name="+muxName)
			args = append(args, "vtee.", "!", "queue", "max-size-time=4000000000", "max-size-buffers=0", "max-size-bytes=0", "!", muxName+".")
			args = append(args, "atee.", "!", "queue", "max-size-time=4000000000", "max-size-buffers=0", "max-size-bytes=0", "!", muxName+".")
			args = append(args, muxName+".", "!", "srtsink", "uri="+escaped)
		} else {
			// Standard RTMP output. The rtmpsink node points to the local cleartext MediaMTX.
			// Generous 4s muxer queues prevent audio queue saturation when x264enc uses
			// lookahead / B-frames (broadcast modes) where video latency exceeds GStreamer's 1s default queue.
			args = append(args, "flvmux", "name="+muxName, "streamable=true")
			args = append(args, "vtee.", "!", "queue", "max-size-time=4000000000", "max-size-buffers=0", "max-size-bytes=0", "!", muxName+".video")
			args = append(args, "atee.", "!", "queue", "max-size-time=4000000000", "max-size-buffers=0", "max-size-bytes=0", "!", muxName+".audio")
			args = append(args, muxName+".", "!", "rtmpsink", "location="+escaped)
		}
	}

	return args, nil
}
