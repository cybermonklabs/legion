package projectaccess

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/accesswire"
)

// Why Dispatch gave no access list, beside dispatchread's errors.
var (
	ErrListLocked      = errors.New("projectaccess: a change of access that is still open holds up dispatch's access list")
	ErrListUnavailable = errors.New("projectaccess: dispatch cannot give its access list now")
	ErrListMalformed   = errors.New("projectaccess: dispatch's answer is no access list")
	ErrListRefused     = errors.New("projectaccess: dispatch refused the question for its access list")
)

// AccessList asks Dispatch question.
func (c *Client) AccessList(ctx context.Context, question accesswire.Question) (accesswire.Answer, error) {
	return accesswire.Answer{}, nil
}
