//go:build testhooks

package apitest

import "github.com/sjawhar/envoy/internal/dispatch/doctext"

type DocumentsTestOptions struct {
	SpecRoots string
	Text      doctext.Codec
}
