package beside

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

var pictureLink = regexp.MustCompile(`!\[(?:\\.|[^\\\]\n]){0,512}\]\(dispatch://(agent/)?([^\s()/]+)/artifact/([^\s()/@]+)@v([1-9][0-9]{0,18})(?:\s{1,4}"(?:\\.|[^\\"]){0,256}")?\)`)

var issueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

const (
	picturesMost      = 8
	pictureMostBytes  = 3_750_000
	picturesMostBytes = 7 << 20
	picturesWait      = 30 * time.Second
)

func (l *link) pictures(ctx context.Context, body string) []acp.ContentBlock {
	ctx, done := context.WithTimeout(ctx, picturesWait)
	defer done()
	var blocks []acp.ContentBlock
	left := picturesMostBytes
	links := pictureLink.FindAllStringSubmatch(body, picturesMost+1)
	for _, found := range links[:min(len(links), picturesMost)] {
		holder := "projects/"
		switch {
		case found[1] != "":
			holder = "agents/"
		case issueKey.MatchString(found[2]):
			holder = "issues/"
		}
		raw, err := l.fetch(ctx, http.MethodGet, l.DispatchURL+"/api/v1/"+holder+found[2]+"/artifacts/"+found[3]+"/versions/"+found[4], nil)
		kind := http.DetectContentType(raw)
		if err != nil || !strings.HasPrefix(kind, "image/") || len(raw) > pictureMostBytes || len(raw) > left {
			l.Log.Warn("a picture of a person's message was left out", "bytes", len(raw), "kind", kind, "error", err)
			blocks = append(blocks, acp.TextBlock("(A picture could not be loaded: dispatch://"+found[1]+found[2]+"/artifact/"+found[3]+"@v"+found[4]+")"))
			continue
		}
		left -= len(raw)
		blocks = append(blocks, acp.ImageBlock(base64.StdEncoding.EncodeToString(raw), kind))
	}
	if len(links) > picturesMost {
		blocks = append(blocks, acp.TextBlock(fmt.Sprintf("(Only the first %d pictures were loaded. The links of the others are in the text.)", picturesMost)))
	}
	return blocks
}
