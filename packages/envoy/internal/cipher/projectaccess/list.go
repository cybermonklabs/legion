package projectaccess

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
)

// Errors returned by AccessList, beside dispatchread's transport and account errors.
var (
	ErrListLocked      = errors.New("projectaccess: an open access change prevents Dispatch from answering")
	ErrListUnavailable = errors.New("projectaccess: Dispatch cannot answer the access-list question now")
	ErrListMalformed   = errors.New("projectaccess: Dispatch returned a malformed access-list answer")
	ErrListRefused     = errors.New("projectaccess: Dispatch refused the access-list question")
)

const accessListPath = "/api/v2/access/list"

var maxListAnswerBytes = base64.StdEncoding.EncodedLen(accesswire.MaxPackedListBytes) + maxAnswerBytes

// AccessList sends one question without caching or retrying. The caller verifies the signed answer with accesswire.Keys.Judge.
func (c *Client) AccessList(ctx context.Context, question accesswire.Question) (accesswire.Answer, error) {
	body, err := json.Marshal(question)
	if err != nil {
		return accesswire.Answer{}, fmt.Errorf("projectaccess: encode the access-list question: %w", err)
	}
	response, err := c.read.Limited(maxListAnswerBytes).Post(ctx, c.Commit, accessListPath, body)
	if err != nil {
		if errors.Is(err, dispatchread.ErrTooLong) {
			return accesswire.Answer{}, fmt.Errorf("%w: %w", ErrListMalformed, err)
		}
		return accesswire.Answer{}, err
	}
	if response.Status != http.StatusOK {
		cause := ErrListRefused
		switch {
		case response.Status == http.StatusServiceUnavailable && dispatchread.RefusalCode(response.Body) == "ACCESS_LIST_LOCKED":
			cause = ErrListLocked
		case response.Status >= 500, response.Status == http.StatusTooManyRequests, response.Status == http.StatusRequestTimeout:
			cause = ErrListUnavailable
		}
		return accesswire.Answer{}, fmt.Errorf("%w: status %d", cause, response.Status)
	}
	var answer accesswire.Answer
	if err := json.Unmarshal(response.Body, &answer); err != nil {
		return accesswire.Answer{}, fmt.Errorf("%w: %w", ErrListMalformed, err)
	}
	if answer.Signed == "" {
		return accesswire.Answer{}, ErrListMalformed
	}
	return answer, nil
}
