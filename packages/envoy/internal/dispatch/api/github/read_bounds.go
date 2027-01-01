package github

import (
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
)

const (
	snippetReadBound        = dispatchgithub.SnippetReadTimeout + httpanswer.OwnBoundMargin
	snippetRefreshReadBound = githuboauth.Timeout + httpanswer.OwnBoundMargin
)
