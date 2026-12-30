package github

import (
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	snippetReadBound        = store.GitHubSnippetReadTimeout + httpanswer.OwnBoundMargin
	snippetRefreshReadBound = githuboauth.Timeout + httpanswer.OwnBoundMargin
)
