package beside

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/roundtrip"
)

func (l *link) picturesOld(ctx context.Context, body string) []acp.ContentBlock {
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

func TestLiveOldAndNewPictures(t *testing.T) {
	body, err := os.ReadFile(os.Getenv("LIVE_BODY"))
	require.NoError(t, err)
	var asked []string
	l := &link{Settings: Settings{DispatchURL: os.Getenv("LIVE_URL"), Log: slog.New(slog.NewTextHandler(os.Stdout, nil))}, http: &http.Client{Timeout: callTimeout, Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		r.Header.Set("Authorization", "Bearer "+os.Getenv("LIVE_TOKEN"))
		answer, err := http.DefaultTransport.RoundTrip(r)
		if err == nil {
			asked = append(asked, fmt.Sprintf("%d %s", answer.StatusCode, r.URL.RequestURI()))
		}
		return answer, err
	})}}
	before := l.picturesOld(t.Context(), string(body))
	t.Logf("before, %d requests:\n%s", len(asked), strings.Join(asked, "\n"))
	asked = nil
	after := l.pictures(t.Context(), string(body))
	t.Logf("after, %d requests:\n%s", len(asked), strings.Join(asked, "\n"))
	require.NotContains(t, strings.Join(asked, "\n"), "/api/v1/")
	pictures := 0
	for _, block := range after {
		if block.Image != nil {
			pictures++
		} else {
			t.Log(block.Text.Text)
		}
	}
	require.Equal(t, 3, pictures)
	require.Len(t, after, 8)
	require.Equal(t, before, after)
}
