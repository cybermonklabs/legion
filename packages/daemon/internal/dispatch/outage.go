package dispatch

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire/legion"
)

type OutageJoin struct {
	Project   string
	Item      int64
	Effect    int64
	Kind      string
	Subject   string
	Episode   int64
	LastError string
}

type outageBody struct {
	Action    string `json:"action"`
	Item      int64  `json:"item"`
	Effect    int64  `json:"effect"`
	Kind      string `json:"kind,omitempty"`
	Subject   string `json:"subject,omitempty"`
	Episode   int64  `json:"episode,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

type OutageReceipt struct {
	Issue       string `json:"issue"`
	Disposition string `json:"-"`
}

// AlreadyRecorded requires an explicit disposition; older servers send none.
func (r OutageReceipt) AlreadyRecorded() bool { return r.Disposition == legion.OutageAlreadyRecorded }

func OutageKey(project string, item, effect int64) string {
	return fmt.Sprintf("core-outage:%s:%d:%d", project, item, effect)
}

func outagePath(project string) string {
	return internalProjectPath(project) + "/outages"
}

func (c *HTTPClient) OutageJoin(ctx context.Context, join OutageJoin) (OutageReceipt, error) {
	var answer OutageReceipt
	headers, err := c.exchange(ctx, c.httpClient, http.MethodPost, outagePath(join.Project), OutageKey(join.Project, join.Item, join.Effect), outageBody{
		Action: "join", Item: join.Item, Effect: join.Effect, Kind: join.Kind, Subject: join.Subject,
		Episode: join.Episode, LastError: join.LastError,
	}, &answer)
	if err != nil {
		return OutageReceipt{}, fmt.Errorf("join outage item %d of %s: %w", join.Item, join.Project, err)
	}
	answer.Disposition = headers.Get(legion.OutageEffectDispositionHeader)
	return answer, nil
}

// OutageEnd accepts older successful replies that contained no usable receipt.
func (c *HTTPClient) OutageEnd(ctx context.Context, project string, item, effect int64) (OutageReceipt, error) {
	headers, err := c.exchange(ctx, c.httpClient, http.MethodPost, outagePath(project), OutageKey(project, item, effect),
		outageBody{Action: "end", Item: item, Effect: effect}, nil)
	if err != nil {
		return OutageReceipt{}, fmt.Errorf("end outage item %d of %s: %w", item, project, err)
	}
	return OutageReceipt{Disposition: headers.Get(legion.OutageEffectDispositionHeader)}, nil
}
