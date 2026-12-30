//go:build testhooks

package apitest

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type DownloadRoute struct {
	Name       string
	Owner      string
	ReadsIssue bool
	Version    func(artifact model.Artifact, number int) string
}
