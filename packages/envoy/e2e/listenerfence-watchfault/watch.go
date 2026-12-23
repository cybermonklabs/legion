package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

type podAPI struct {
	origin string
	client *http.Client
	token func() (string, error)
}

type watchEvent struct {
	Type string `json:"type"`
	Object json.RawMessage `json:"object"`
}

func (k podAPI) request(ctx context.Context, method, path string, input any) (*http.Response,error) {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil { return nil,err }
		body = bytes.NewReader(encoded)
	}
	token, err := k.token()
	if err != nil { return nil,err }
	req, err := http.NewRequestWithContext(ctx,method,k.origin+path,body)
	if err != nil { return nil,err }
	req.Header.Set("Authorization","Bearer "+token)
	req.Header.Set("Accept","application/json")
	req.Header.Set("Cache-Control","no-cache")
	if input != nil { req.Header.Set("Content-Type","application/json") }
	return k.client.Do(req)
}

func readAPIResult(response *http.Response, dest any) error {
	defer response.Body.Close()
	return json.NewDecoder(io.LimitReader(response.Body,4<<20)).Decode(dest)
}

func (k podAPI) stop(ctx context.Context, target oauthwire.DeliveryFenceTarget, grace int64) (receipt oauthwire.DeliveryFenceReceipt, err error) {
	if grace <= 0 || target.UID == "" || target.Namespace == "" || target.Name == "" || target.Container == "" || strings.ContainsAny(target.Namespace+target.Name,"/,=") {
		return receipt,fmt.Errorf("need exact broker Pod target and positive grace period")
	}
	collection := "/api/v1/namespaces/"+url.PathEscape(target.Namespace)+"/pods"
	path := collection+"/"+url.PathEscape(target.Name)
	resp, err := k.request(ctx,http.MethodGet,path,nil)
	if err != nil { return receipt,err }
	var before oauthwire.FencePod
	if err := readAPIResult(resp,&before); resp.StatusCode != 200 || err != nil || !before.IsTarget(target) || before.DeletionTimestamp != nil {
		return receipt,fmt.Errorf("GET did not prove the exact live Pod UID %s",target.UID)
	}
	receipt.StartVersion = before.ResourceVersion
	query := url.Values{
		"watch":{"true"},"fieldSelector":{"metadata.name="+target.Name},
		"resourceVersion":{before.ResourceVersion},"resourceVersionMatch":{"NotOlderThan"},
		"allowWatchBookmarks":{"true"},"sendInitialEvents":{"true"},
	}
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err = k.request(watchCtx,http.MethodGet,collection+"?"+query.Encode(),nil)
	if err != nil { return receipt,err }
	defer resp.Body.Close()
	if resp.StatusCode != 200 { return receipt,fmt.Errorf("opening exact Pod watch: HTTP %d",resp.StatusCode) }
	events := make(chan watchEvent, 4)
	go func(body io.Reader) {
		defer close(events)
		defer cancel()
		dec := json.NewDecoder(body)
		for {
			var event watchEvent
			if dec.Decode(&event) != nil || event.Type == "ERROR" {
				return
			}
			select { case events <- event: case <-watchCtx.Done(): return }
		}
	}(resp.Body)
	var previous oauthwire.FencePod
	for receipt.InitialBookmark == "" {
		e, err := nextPodEvent(ctx,events)
		if err != nil { return receipt,err }
		if e.Type == "BOOKMARK" {
			var mark struct{ Metadata struct { ResourceVersion string; Annotations map[string]string } }
			if json.Unmarshal(e.Object,&mark) != nil || mark.Metadata.ResourceVersion == "" { return receipt,fmt.Errorf("invalid watch bookmark") }
			if mark.Metadata.Annotations["k8s.io/initial-events-end"] == "true" { receipt.InitialBookmark = mark.Metadata.ResourceVersion }
			continue
		}
		if e.Type != "ADDED" || previous.UID != "" || json.Unmarshal(e.Object,&previous) != nil || !previous.IsTarget(target) || previous.DeletionTimestamp != nil {
			return receipt,fmt.Errorf("unexpected initial Pod watch object for UID %s",target.UID)
		}
	}
	receipt.Running, receipt.RunningID = previous, previous.RunningPublisher(target.Container)
	if receipt.RunningID == "" { return receipt,fmt.Errorf("watch did not observe the publisher running with a known container ID") }
	// Both preconditions matter. A competing delete, change of runtime status, or
	// replacement between the watched running state and this request cannot pass.
	resp, err = k.request(watchCtx,http.MethodDelete,path,map[string]any{
		"apiVersion":"v1","kind":"DeleteOptions","gracePeriodSeconds":grace,
		"preconditions":map[string]string{"uid":target.UID,"resourceVersion":previous.ResourceVersion},
	})
	if err != nil { return receipt,err }
	var answer oauthwire.FencePod
	receipt.DeleteHTTP, receipt.Grace = resp.StatusCode, grace
	if err := readAPIResult(resp,&answer); (receipt.DeleteHTTP != 200 && receipt.DeleteHTTP != 202) || err != nil || !answer.FencePodMetadata.IsTarget(target) || !answer.Graceful() || *answer.DeletionGrace > grace {
		return receipt,fmt.Errorf("the exact UID delete did not return a positive-grace Pod receipt: HTTP %d",receipt.DeleteHTTP)
	}
	receipt.DeleteResponse = answer.FencePodMetadata
	for receipt.Deleted.UID == "" {
		e, err := nextPodEvent(ctx,events)
		if err != nil { return receipt,err }
		if e.Type == "BOOKMARK" { continue }
		var p oauthwire.FencePod
		if (e.Type != "MODIFIED" && e.Type != "DELETED") || json.Unmarshal(e.Object,&p) != nil || !p.IsTarget(target) || !p.SameInventory(receipt.Running) {
			return receipt,fmt.Errorf("watch changed the exact target or its container inventory")
		}
		if receipt.Terminating.UID == "" {
			if e.Type != "MODIFIED" || p.ResourceVersion != answer.ResourceVersion || !p.Graceful() || !p.DeletionTimestamp.Equal(*answer.DeletionTimestamp) || *p.DeletionGrace != *answer.DeletionGrace || p.RunningPublisher(target.Container) != receipt.RunningID {
				return receipt,fmt.Errorf("watch did not observe the fencer's own graceful delete with publisher still running")
			}
			receipt.Terminating = p
		} else if e.Type == "DELETED" {
			if receipt.Terminal.UID == "" || !p.FullyTerminated(target.Container,receipt.RunningID) { return receipt,fmt.Errorf("Pod deleted without complete watched terminal status") }
			receipt.Deleted = p
		} else if receipt.Terminal.UID != "" {
			if !p.FullyTerminated(target.Container,receipt.RunningID) { return receipt,fmt.Errorf("complete terminal status did not remain final") }
		} else {
			if !p.Graceful() || !p.DeletionTimestamp.Equal(*receipt.Terminating.DeletionTimestamp) || *p.DeletionGrace != *receipt.Terminating.DeletionGrace {
				return receipt,fmt.Errorf("grace period changed before observed termination")
			}
			if p.FullyTerminated(target.Container,receipt.RunningID) && previous.RunningPublisher(target.Container) == receipt.RunningID {
				receipt.Terminal = p
			} else if p.RunningPublisher(target.Container) != receipt.RunningID {
				return receipt,fmt.Errorf("publisher left running without same-ID, whole-Pod terminal evidence")
			}
		}
		previous = p
	}
	// Do not use DELETE's result or watch DELETED in place of a most-recent GET.
	resp, err = k.request(watchCtx,http.MethodGet,path,nil)
	if err != nil { return receipt,err }
	var missing struct { Kind, Reason string; Code int; Details struct { Name, Kind string } }
	if err := readAPIResult(resp,&missing); resp.StatusCode != 404 || err != nil || missing.Kind != "Status" || missing.Reason != "NotFound" || missing.Code != 404 || missing.Details.Name != target.Name || missing.Details.Kind != "pods" {
		return receipt,fmt.Errorf("following authenticated GET did not return Pod NotFound (HTTP %d)",resp.StatusCode)
	}
	// Observe a queued watch failure or same-name replacement even if the GET
	// also returned. A watch that closed or reported 410 is never resumed.
	for {
		select {
		case <-watchCtx.Done(): return receipt,fmt.Errorf("watch lost continuity through the final GET: %w",watchCtx.Err())
		case next, ok := <-events:
			if !ok || next.Type != "BOOKMARK" { return receipt,fmt.Errorf("watch lost continuity through the final GET") }
		default:
			receipt.NotFoundHTTP = resp.StatusCode
			return receipt,receipt.Validate(target)
		}
	}
}

func nextPodEvent(ctx context.Context, events <-chan watchEvent) (watchEvent,error) {
	select {
	case <-ctx.Done(): return watchEvent{},ctx.Err()
	case e,ok := <-events:
		if !ok { return watchEvent{},fmt.Errorf("Pod watch ended or expired; stop remains unknown") }
		return e,nil
	}
}
