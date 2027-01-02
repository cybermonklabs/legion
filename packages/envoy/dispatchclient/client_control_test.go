package dispatchclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/tools"
)

type Options struct {
	BaseURL     string
	Doer        Doer
	Clock       Clock
	UserAgent   string
	Deadline    time.Duration
	Cache       string
	Index       Index
	RefreshDoer func(context.Context) (Doer, error)
}

type controlClient struct{ opts Options }

func New(opts Options) Client { return controlClient{opts} }

func (c controlClient) Send(ctx context.Context, req Request, result any) (Answer, error) {
	path := req.Route.Path
	for name, value := range req.Path {
		path = strings.ReplaceAll(path, "{"+name+"}", url.PathEscape(value))
	}
	if query := req.Query.Encode(); query != "" {
		path += "?" + query
	}
	var body []byte
	if req.Body != nil {
		var err error
		body, err = json.Marshal(req.Body)
		if err != nil {
			return Answer{}, err
		}
	}
	answer, err := c.Raw(ctx, req.Route.Method, path, nil, body)
	if err == nil && result != nil {
		err = json.Unmarshal(answer.Body, result)
	}
	return answer, err
}

func (c controlClient) Raw(ctx context.Context, method, path string, header http.Header, body []byte) (Answer, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.opts.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return Answer{}, err
	}
	if header != nil {
		req.Header = header.Clone()
	}
	resp, err := c.opts.Doer.Do(req)
	if err != nil {
		return Answer{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err == nil && resp.StatusCode >= 400 {
		err = fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return Answer{Status: resp.StatusCode, Header: resp.Header, Body: data}, err
}

func (controlClient) Mode(context.Context) (Mode, error) { return Keyed, nil }

type controlIndex struct{ client controlClient }

func NewIndex(opts Options) Index { return controlIndex{controlClient{opts}} }

func (i controlIndex) Check(ctx context.Context, route tools.Route, _, _ []string) error {
	if route.Document == tools.Unlisted {
		_, err := i.client.Raw(ctx, "GET", string(tools.Public), nil, nil)
		return err
	}
	return nil
}

type Document struct{}
type Operation struct{ QueryKeys, BodyMembers []string }

func ParseDocument([]byte) (Document, error) { return Document{}, nil }

func (Document) Operation(string, string) (Operation, bool) { return Operation{}, false }

func StepKey(_, step string) string { return step }

func Digest(string, any) (string, error) { return "", nil }
