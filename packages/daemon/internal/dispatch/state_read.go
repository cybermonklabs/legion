package dispatch

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/legion"
)

// ForStateReads returns a client using the validated HTTPS origin, or this client if the origin is empty.
func (c *HTTPClient) ForStateReads(origin string) *HTTPClient {
	if origin == "" {
		return c
	}
	reply := *c
	reply.baseURL = origin
	return &reply
}

// StateReadsUseHTTPS reports whether the configured Dispatch origin can receive a snapshot.
func (c *HTTPClient) StateReadsUseHTTPS() bool {
	return strings.HasPrefix(c.baseURL, "https://")
}

// StateReadFenceRaised reports whether Dispatch requires the daemon's held epoch for this project.
func (c *HTTPClient) StateReadFenceRaised(ctx context.Context, project string) (bool, error) {
	path := "/api/v2/projects/" + url.PathEscape(project) + "/legion/fence"
	bounded, cancel := c.bounded(ctx, http.MethodGet, path)
	defer cancel()
	var fence struct {
		Project string `json:"project"`
		Epoch   *int64 `json:"epoch"`
	}
	_, err := c.stateReadExchange(bounded, http.MethodGet, path, 0, "", nil, &fence, http.StatusOK)
	if NoRouteAtV2(err) || NoRoute(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if fence.Project != project || fence.Epoch == nil || *fence.Epoch < 0 {
		return false, fmt.Errorf("Dispatch returned an invalid Legion fence for %s", project)
	}
	return *fence.Epoch > 0, nil
}

// CheckIn reports the daemon's current state position and returns any granted whole read.
func (c *HTTPClient) CheckIn(ctx context.Context, project string, epoch int64, info legion.CheckIn) (*legion.StateReadGrant, error) {
	path := "/api/v2/projects/" + url.PathEscape(project) + "/legion/check-in"
	bounded, cancel := c.bounded(ctx, http.MethodPut, path)
	defer cancel()
	body, err := c.encode(info)
	if err != nil {
		return nil, fmt.Errorf("encode Dispatch check-in: %w", err)
	}
	var grant legion.StateReadGrant
	status, err := c.stateReadExchange(bounded, http.MethodPut, path, epoch, project, body, &grant, http.StatusOK, http.StatusNoContent)
	if status == http.StatusNoContent || NoRouteAtV2(err) || NoRoute(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(grant.RequestID)
	if err != nil || id == uuid.Nil || id.String() != grant.RequestID || grant.UploadBy.IsZero() {
		return nil, fmt.Errorf("Dispatch returned an invalid state read grant for %s", project)
	}
	return &grant, nil
}

// UploadStateRead sends one observed-state body for an accepted read.
func (c *HTTPClient) UploadStateRead(ctx context.Context, project, id string, epoch int64, body []byte) error {
	if len(body) == 0 || len(body) > legion.StateReadMaxBytes {
		return fmt.Errorf("Dispatch state read body has %d bytes; must have 1 to %d", len(body), legion.StateReadMaxBytes)
	}
	bounded, cancel := context.WithTimeout(ctx, legion.StateReadTransferWindow)
	defer cancel()
	path := "/api/v2/projects/" + url.PathEscape(project) + "/legion/state-reads/" + url.PathEscape(id)
	for delay := 100 * time.Millisecond; ; delay = min(2*delay, time.Second) {
		_, err := c.stateReadExchange(bounded, http.MethodPut, path, epoch, project, body, nil, http.StatusNoContent)
		if !NoRouteAtV2(err) && !NoRoute(err) {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-bounded.Done():
			timer.Stop()
			return bounded.Err()
		case <-timer.C:
		}
		if err := bounded.Err(); err != nil {
			return err
		}
	}
}

func (c *HTTPClient) stateReadExchange(ctx context.Context, method, path string, epoch int64, project string, body []byte, into any, statuses ...int) (int, error) {
	if !c.StateReadsUseHTTPS() {
		return 0, fmt.Errorf("Dispatch state reads require an HTTPS Dispatch origin")
	}
	var headers http.Header
	if epoch > 0 {
		headers = http.Header{"Legion-Epoch": {project + "/" + strconv.FormatInt(epoch, 10)}}
	}
	response, err := c.open(ctx, c.readBack, method, path, "", body, headers)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	status := response.StatusCode
	if status == http.StatusNoContent && slices.Contains(statuses, status) {
		return status, nil
	}
	const replyLimit = 8 << 10
	payload, err := io.ReadAll(io.LimitReader(response.Body, replyLimit+1))
	if err != nil {
		return 0, c.unreadAnswer(method, path, err)
	}
	if !slices.Contains(statuses, status) {
		if len(payload) > replyLimit {
			payload = nil
		}
		return status, dispatchError(status, response.Status, payload)
	}
	if len(payload) > replyLimit {
		return 0, fmt.Errorf("Dispatch %s %s response exceeds %d bytes", method, path, replyLimit)
	}
	if err := c.decode(payload, into); err != nil {
		return 0, fmt.Errorf("decode Dispatch %s %s response: %w", method, path, err)
	}
	return status, nil
}
