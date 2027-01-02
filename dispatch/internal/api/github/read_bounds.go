package github

import (
	dispatchgithub "github.com/cybermonklabs/legion/dispatch/internal/github"
	"github.com/cybermonklabs/legion/dispatch/internal/githuboauth"
	"github.com/cybermonklabs/legion/dispatch/internal/httpanswer"
)

const (
	snippetReadBound        = dispatchgithub.SnippetReadTimeout + httpanswer.OwnBoundMargin
	snippetRefreshReadBound = githuboauth.Timeout + httpanswer.OwnBoundMargin
)
