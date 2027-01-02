package core

import (
	"context"
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ProjectKeptIssueAnswer(ctx context.Context, q store.Queryer, named string, status int, body []byte, kept refusalform.Form) ([]byte, error) {
	body, err := withoutKeptIssueEligibility(ctx, body)
	if err != nil {
		return nil, err
	}
	if body, err = withoutKeptPriorities(ctx, status, body, kept); err != nil {
		return nil, err
	}
	if body, err = withoutKeptHiddenAdvances(ctx, q, status, body); err != nil {
		return nil, err
	}
	return ProjectKeptIssueKeys(ctx, q, named, status, body, kept)
}

func withoutKeptIssueEligibility(ctx context.Context, body []byte) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	if !mounted || route.Version != ApiV1 || !answersIssue(route.Shape) {
		return body, nil
	}
	return rewriteKeptIssues(body, withoutIssueEligibility)
}

func withoutKeptPriorities(ctx context.Context, status int, body []byte, kept apirefusal.Form) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	_, limited := RestrictedPersonViewer(ctx)
	if !limited || !mounted || !answersIssue(route.Shape) && !refusesOverIssues(route.Shape, status) {
		return body, nil
	}
	if status >= http.StatusBadRequest {
		details, err := readKeptRefusalDetails(body, kept)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(PriorityRefusals, func(code apicode.Code) bool { return code.Name() == details.Code }) {
			return withoutReason(body, kept)
		}
	}
	return rewriteKeptIssues(body, withoutIssuePriorities)
}

func ProjectKeptIssueKeys(ctx context.Context, q store.Queryer, named string, status int, body []byte, kept refusalform.Form) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	if !mounted || !ViewerHidesRows(ctx) || !answersIssue(route.Shape) && !refusesOverIssues(route.Shape, status) {
		return body, nil
	}
	refused := status >= http.StatusBadRequest
	if refused {
		var err error
		if body, err = withoutWaitedIssueNotFound(ctx, q, body, kept); err != nil {
			return nil, err
		}
	}
	var keys []string
	records := func(key string) bool { keys = append(keys, key); return false }
	looksBelow := refused
	if _, err := (keptIssueSight{Hides: records, LeavesOut: func(key string) bool {
		looksBelow = true
		return records(key)
	}, Kept: kept}).Project(body, refused); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return body, nil
	}
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	var below map[string]bool
	if err == nil && looksBelow {
		below, err = BelowHiddenIssues(ctx, q, named)
	}
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issue details from a kept reply", "route", RouteName(ctx), "error", err)
	} else if len(hidden) == 0 && len(below) == 0 {
		return body, nil
	}
	hides := func(key string) bool { return err != nil || hidden[key] || refused && below[key] }
	return keptIssueSight{Hides: hides, LeavesOut: func(key string) bool {
		return key != named && (hides(key) || below[key])
	}, Kept: kept}.Project(body, refused)
}

func withoutWaitedIssueNotFound(ctx context.Context, q store.Queryer, body []byte, kept refusalform.Form) ([]byte, error) {
	details, err := readKeptRefusalDetails(body, kept)
	if err != nil || !waitedIssueNotFound.MatchString(details.Reason) {
		return body, err
	}
	viewer, _ := ViewerFrom(ctx)
	misses, err := MissesProject(ctx, q, viewer)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit the reason of a kept refusal whose reader is unverified", "route", RouteName(ctx), "error", err)
	} else if !misses {
		return body, nil
	}
	return withoutReason(body, kept)
}
