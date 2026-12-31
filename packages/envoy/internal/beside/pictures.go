package beside

import (
	"context"
	"encoding/base64"
	"net/http"
	"regexp"
	"strings"

	acp "github.com/coder/acp-go-sdk"
)

// pictureLink is a picture in a text of Dispatch, as PICTURE_SYNTAX in
// packages/contracts/src/dispatch-text-rules.ts has it. The groups are "agent/", the session, issue or
// project that holds the picture, its name and its version.
var pictureLink = regexp.MustCompile(`!\[(?:\\.|[^\\\]\n]){0,512}\]\(dispatch://(agent/)?([^\s()/]+)/artifact/([^\s()/@]+)@v([1-9][0-9]{0,18})(?:\s{1,4}"(?:\\.|[^\\"]){0,256}")?\)`)

var issueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

const (
	picturesMost = 8
	// A model takes no larger one (PICTURE_SHOWN_MAX_BYTES in packages/contracts).
	pictureMostBytes = 3_750_000
	// The launcher reads a line of at most 10 MiB, and base64 makes three bytes four.
	picturesMostBytes = 7 << 20
)

// pictures reads the pictures of a person's message. One that it leaves out is still named in the
// text, where the agent can read it with dispatch doc-read.
func (l *link) pictures(ctx context.Context, body string) []acp.ContentBlock {
	var blocks []acp.ContentBlock
	left := picturesMostBytes
	for _, found := range pictureLink.FindAllStringSubmatch(body, picturesMost) {
		holder := "projects/"
		switch {
		case found[1] != "":
			holder = "agents/"
		case issueKey.MatchString(found[2]):
			holder = "issues/"
		}
		raw, err := l.fetch(ctx, http.MethodGet, l.DispatchURL+"/api/v1/"+holder+found[2]+"/artifacts/"+found[3]+"/versions/"+found[4], nil)
		if err != nil {
			l.Log.Warn("a picture of a person's message was not read", "error", err)
			continue
		}
		kind := http.DetectContentType(raw)
		if !strings.HasPrefix(kind, "image/") || len(raw) > pictureMostBytes || len(raw) > left {
			continue
		}
		left -= len(raw)
		blocks = append(blocks, acp.ImageBlock(base64.StdEncoding.EncodeToString(raw), kind))
	}
	return blocks
}
