package awsbody

import (
	"io"
	"net/http"

	"github.com/aws/aws-sdk-go-v2/aws"
)

func Client(inner aws.HTTPClient) aws.HTTPClient {
	return client{inner: inner}
}

type client struct {
	inner aws.HTTPClient
}

func (c client) Do(request *http.Request) (*http.Response, error) {
	if request.Body != nil && request.Body != http.NoBody {
		sent := *request
		sent.Body = readCloser{request.Body}
		request = &sent
	}
	return c.inner.Do(request)
}

type readCloser struct {
	io.ReadCloser
}
