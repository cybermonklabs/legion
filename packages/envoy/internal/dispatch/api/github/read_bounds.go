package github

import (
	dispatchgithub "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githuboauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
)

const (
	snippetReadBound        = dispatchgithub.SnippetReadTimeout + httpanswer.OwnBoundMargin
	snippetRefreshReadBound = githuboauth.Timeout + httpanswer.OwnBoundMargin
)
