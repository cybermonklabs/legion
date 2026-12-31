//go:build testhooks

package apitest

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type DownloadRoute struct {
	Name       string
	Owner      string
	ReadsIssue bool
	Version    func(artifact model.Artifact, number int) string
}
