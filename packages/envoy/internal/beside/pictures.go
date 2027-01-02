package beside

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
		raw, err := l.picture(ctx, found[1] != "", found[2], found[3], found[4])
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

func (l *link) picture(ctx context.Context, agent bool, holder, slug, version string) ([]byte, error) {
	query := url.Values{"slug": {slug}}
	owners := "projects"
	switch {
	case agent:
		owners = "agents"
	case issueKey.MatchString(holder):
		owners = "issues"
	default:
		query.Set("issue", "none")
	}
	raw, err := l.fetch(ctx, http.MethodGet, l.DispatchURL+"/api/v2/"+owners+"/"+url.PathEscape(holder)+"/artifacts?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var page struct {
		Items []struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil, err
	}
	for _, one := range page.Items {
		if one.Slug == slug && one.ID != "" {
			return l.fetch(ctx, http.MethodGet, l.DispatchURL+"/api/v2/artifacts/"+url.PathEscape(one.ID)+"/versions/"+version, nil)
		}
	}
	return nil, errors.New("no artifact " + slug + " is listed for " + holder)
}
