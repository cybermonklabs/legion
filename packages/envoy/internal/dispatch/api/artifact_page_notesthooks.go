//go:build !testhooks

package api

import "net/http"

func applyArtifactFrameControl(http.ResponseWriter, *http.Request, string, string, int) {}
