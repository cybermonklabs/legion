package delivery

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/agenthost/abi"
)

var pictureLink = regexp.MustCompile(`!\[(?:\\.|[^\\\]\n]){0,512}\]\(dispatch://(agent/)?([^\s()/]+)/artifact/([^\s()/@]+)@v([1-9][0-9]{0,18})(?:\s{1,4}"(?:\\.|[^\\"]){0,256}")?\)`)

// PictureLink is one picture that a person's message links: an artifact of an issue, a project or
// an agent, at one version.
type PictureLink struct {
	Agent   bool
	Owner   string
	Slug    string
	Version string
}

func (l PictureLink) String() string {
	agent := ""
	if l.Agent {
		agent = "agent/"
	}
	return "dispatch://" + agent + l.Owner + "/artifact/" + l.Slug + "@v" + l.Version
}

// PictureFetcher loads the bytes of a picture that a person's message links.
type PictureFetcher interface {
	Fetch(ctx context.Context, link PictureLink) ([]byte, error)
}

// Picture is a loaded picture: its detected media type and its bytes.
type Picture struct {
	Link PictureLink
	Kind string
	Data []byte
}

// PictureSink is a Sink that also shows pictures. Delivery gives it the pictures of a person's
// message; a Sink without it gets a note in the text for each picture.
type PictureSink interface {
	DeliverPictures(ctx context.Context, m abi.Message, pictures []Picture, settled func(abi.Evidence)) error
}

type pictureResult struct {
	pictures []Picture
	notes    []string
}

func loadPictures(ctx context.Context, fetcher PictureFetcher, body string) pictureResult {
	var out pictureResult
	if fetcher == nil {
		return out
	}
	ctx, done := context.WithTimeout(ctx, PicturesWait)
	defer done()
	left := PicturesMostBytes
	links := pictureLink.FindAllStringSubmatch(body, PicturesMost+1)
	for _, found := range links[:min(len(links), PicturesMost)] {
		link := PictureLink{Agent: found[1] != "", Owner: found[2], Slug: found[3], Version: found[4]}
		raw, err := fetcher.Fetch(ctx, link)
		kind := http.DetectContentType(raw)
		if err != nil || !strings.HasPrefix(kind, "image/") || len(raw) > PictureMostBytes || len(raw) > left {
			out.notes = append(out.notes, "(A picture could not be loaded: "+link.String()+")")
			continue
		}
		left -= len(raw)
		out.pictures = append(out.pictures, Picture{Link: link, Kind: kind, Data: raw})
	}
	if len(links) > PicturesMost {
		out.notes = append(out.notes, fmt.Sprintf("(Only the first %d pictures were loaded. The links of the others are in the text.)", PicturesMost))
	}
	return out
}
