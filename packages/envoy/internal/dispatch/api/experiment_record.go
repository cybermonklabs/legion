package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

// ExperimentSettings gives Dispatch access to an experiment's MLflow run.
// If any of MLflowURL, MLflowAudience and MLflowAccount is empty, Dispatch returns a null
// record with the reason.
type ExperimentSettings struct {
	// MLflowURL is DISPATCH_MLFLOW_URL, the https base URL of the MLflow that holds the
	// experiments' runs.
	MLflowURL string
	// MLflowAudience is DISPATCH_MLFLOW_AUDIENCE, the audience of the Google identity token that
	// MLflow's proxy admits.
	MLflowAudience string
	// MLflowAccount is DISPATCH_MLFLOW_ACCOUNT, the service account whose identity token Dispatch
	// mints at IAM Credentials with its own access token (cipherclient.NewAccountIdentity).
	MLflowAccount string
	// IAMCredentialsURL is the origin of IAM Credentials; empty is Google's. A test names its
	// stand-in.
	IAMCredentialsURL string
	// HTTP is the client of the reads of IAM Credentials and MLflow, which follows no redirect; nil
	// is a client that ends each call after a minute.
	HTTP *http.Client
}

const (
	experimentMLflowExperiment  = "linux-proof-experiments"
	experimentMLflowHistoryPage = "25000"
	experimentMLflowMaxPages    = 8
	experimentMLflowTimeout     = time.Minute
	experimentMLflowAnswerBytes = 64 << 20
	experimentMLflowLastMS      = 8_640_000_000_000_000
)

const experimentRecordNotConfigured = "Dispatch's MLflow access is not configured: DISPATCH_MLFLOW_URL, " +
	"DISPATCH_MLFLOW_AUDIENCE and DISPATCH_MLFLOW_ACCOUNT are not all set, so Dispatch reads no experiment's run"

type experimentRecordValuesRead struct {
	CheckedPoints         *float64 `json:"checked.points,omitempty"`
	TotalPoints           *float64 `json:"total.points,omitempty"`
	CheckedBuiltFunctions *float64 `json:"checked.built.functions,omitempty"`
	CheckedBuiltProofs    *float64 `json:"checked.built.proofs,omitempty"`
	CheckedBuiltLinks     *float64 `json:"checked.built.links,omitempty"`
	TotalFunctions        *float64 `json:"total.functions,omitempty"`
}

var experimentRecordMetrics = experimentMembers(experimentRecordValuesRead{})

func experimentRecordValuesOf(points []*float64) experimentRecordValuesRead {
	return experimentRecordValuesRead{points[0], points[1], points[2], points[3], points[4], points[5]}
}

type experimentRecordReadingRead struct {
	At     time.Time                  `json:"at"`
	Step   int64                      `json:"step"`
	Values experimentRecordValuesRead `json:"values"`
}

type experimentRecordRead struct {
	Metrics    []string                      `json:"metrics" nullable:"false"`
	RunID      *string                       `json:"run_id"`
	RunName    *string                       `json:"run_name"`
	Repository *string                       `json:"repository"`
	Readings   []experimentRecordReadingRead `json:"readings" nullable:"false"`
	Reason     *string                       `json:"reason"`
}

type experimentRecordUnknown string

func (u experimentRecordUnknown) Error() string { return string(u) }

func (s *server) experimentRecord(ctx context.Context, id string, from, to time.Time) (*experimentRecordRead, *time.Time, *time.Time, *string) {
	settings := s.deps.Experiments
	if settings.MLflowURL == "" || settings.MLflowAudience == "" || settings.MLflowAccount == "" {
		reason := experimentRecordNotConfigured
		return nil, nil, nil, &reason
	}
	record := &experimentRecordRead{Metrics: slices.Clone(experimentRecordMetrics), Readings: []experimentRecordReadingRead{}}
	run, observedAt, err := s.readExperimentRun(ctx, settings, id)
	if run != nil {
		record.RunID, record.RunName, record.Repository = &run.id, &run.name, run.repository
	}
	if err == nil {
		readings, version, inWindow := experimentRecordInWindow(run.readings, from, to)
		if inWindow == nil {
			record.Readings = readings
			return record, observedAt, version, nil
		}
		err = inWindow
	}
	reason, sourceReason := err.Error(), err.Error()
	record.Reason = &reason
	return record, observedAt, nil, &sourceReason
}

type experimentRun struct {
	id, name   string
	repository *string
	readings   []experimentRecordPoint
}

type experimentRecordPoint struct {
	at, step int64
	values   []*float64
}

func (s *server) readExperimentRun(ctx context.Context, settings ExperimentSettings, id string) (*experimentRun, *time.Time, error) {
	if !experimentIDPattern.MatchString(id) {
		return nil, nil, experimentRecordUnknown(experimentNoID)
	}
	ctx, cancel := context.WithTimeout(ctx, experimentMLflowTimeout)
	defer cancel()
	client := settings.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	client = redirects.Refused(client)
	bearer, _, err := cipherclient.NewAccountIdentity(settings.MLflowAccount, settings.MLflowAudience, settings.IAMCredentialsURL, client).Token(ctx)
	if err != nil {
		return nil, nil, experimentRecordUnknown("Dispatch has no identity token to read MLflow with: " + err.Error())
	}
	observedAt := s.clock().Now().UTC()
	mlflow := experimentMLflow{base: strings.TrimRight(settings.MLflowURL, "/"), bearer: bearer, client: client}
	var named struct {
		Experiment struct {
			ExperimentID string `json:"experiment_id"`
		} `json:"experiment"`
	}
	const getByName = "experiments/get-by-name"
	if err := mlflow.call(ctx, getByName, url.Values{"experiment_name": {experimentMLflowExperiment}}, nil, &named); err != nil {
		return nil, &observedAt, err
	}
	if named.Experiment.ExperimentID == "" {
		return nil, &observedAt, experimentMLflowShape(getByName)
	}
	var searched struct {
		Runs []struct {
			Info struct {
				RunID   string  `json:"run_id"`
				RunName *string `json:"run_name"`
			} `json:"info"`
			Data struct {
				Tags []struct {
					Key   string `json:"key"`
					Value string `json:"value"`
				} `json:"tags"`
			} `json:"data"`
		} `json:"runs"`
	}
	const search = "runs/search"
	err = mlflow.call(ctx, search, nil, map[string]any{
		"experiment_ids": []string{named.Experiment.ExperimentID},
		"filter":         "tags.`experiment.id` = '" + id + "'",
		"run_view_type":  "ACTIVE_ONLY",
		"max_results":    2,
	}, &searched)
	if err != nil {
		return nil, &observedAt, err
	}
	for _, listed := range searched.Runs {
		if listed.Info.RunID == "" || listed.Info.RunName == nil {
			return nil, &observedAt, experimentMLflowShape(search)
		}
	}
	switch len(searched.Runs) {
	case 0:
		return nil, &observedAt, experimentRecordUnknown(fmt.Sprintf("MLflow holds no active run of the experiment %s in %s", id, experimentMLflowExperiment))
	case 1:
	default:
		return nil, &observedAt, experimentRecordUnknown(fmt.Sprintf("MLflow holds more than one active run of the experiment %s in %s, "+
			"and an experiment ID names one run, so no run is chosen", id, experimentMLflowExperiment))
	}
	found := searched.Runs[0]
	run := &experimentRun{id: found.Info.RunID, name: *found.Info.RunName}
	for _, tag := range found.Data.Tags {
		if tag.Key == "experiment.repo" {
			run.repository = experimentRepositoryOfTag(tag.Value)
			break
		}
	}
	histories, err := mlflow.histories(ctx, run.id)
	if err != nil {
		return run, &observedAt, err
	}
	run.readings, err = experimentReadingsOf(histories)
	return run, &observedAt, err
}

var experimentGitHubRepository = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9-]+)/([A-Za-z0-9._-]+?)(?:\.git)?/?$`)

func experimentRepositoryOfTag(tag string) *string {
	match := experimentGitHubRepository.FindStringSubmatch(tag)
	if match == nil || match[2] == "." || match[2] == ".." {
		return nil
	}
	repository := match[1] + "/" + match[2]
	return &repository
}

type experimentMLflow struct {
	base, bearer string
	client       *http.Client
}

type experimentMLflowPoint struct {
	Value     json.RawMessage `json:"value"`
	Timestamp *int64          `json:"timestamp"`
	Step      *int64          `json:"step"`
}

func experimentMLflowShape(method string) error {
	return experimentRecordUnknown("MLflow's answer to " + method + " is not of the shape Dispatch reads")
}

func (m experimentMLflow) call(ctx context.Context, method string, query url.Values, body, answer any) error {
	target := m.base + "/api/2.0/mlflow/" + method
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	verb, payload := http.MethodGet, io.Reader(http.NoBody)
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return experimentRecordUnknown("Dispatch could not write its request of " + method + ": " + err.Error())
		}
		verb, payload = http.MethodPost, bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, verb, target, payload)
	if err != nil {
		return experimentRecordUnknown(fmt.Sprintf("Dispatch could not address MLflow's %s: %v", method, redact.Class(err)))
	}
	req.Header.Set("Authorization", "Bearer "+m.bearer)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return experimentRecordUnknown(fmt.Sprintf("MLflow did not answer %s: %v", method, redact.Class(err)))
	}
	defer func() { _ = resp.Body.Close() }()
	switch status := resp.StatusCode; {
	case status == http.StatusUnauthorized || status == http.StatusForbidden || (status >= 300 && status < 400):
		return experimentRecordUnknown(fmt.Sprintf("MLflow refused the read of %s: HTTP %d", method, status))
	case status/100 != 2:
		return experimentRecordUnknown(fmt.Sprintf("MLflow failed the read of %s: HTTP %d", method, status))
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, experimentMLflowAnswerBytes)).Decode(answer); err != nil {
		var syntax *json.SyntaxError
		var typed *json.UnmarshalTypeError
		if errors.As(err, &syntax) || errors.As(err, &typed) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return experimentMLflowShape(method)
		}
		return experimentRecordUnknown(fmt.Sprintf("MLflow did not finish its answer to %s: %v", method, redact.Class(err)))
	}
	return nil
}

func (m experimentMLflow) histories(ctx context.Context, runID string) ([][]experimentMLflowPoint, error) {
	histories := make([][]experimentMLflowPoint, len(experimentRecordMetrics))
	group, ctx := errgroup.WithContext(ctx)
	for index, key := range experimentRecordMetrics {
		group.Go(func() error {
			points, err := m.history(ctx, runID, key)
			histories[index] = points
			return err
		})
	}
	return histories, group.Wait()
}

func (m experimentMLflow) history(ctx context.Context, runID, key string) ([]experimentMLflowPoint, error) {
	var points []experimentMLflowPoint
	query := url.Values{"run_id": {runID}, "metric_key": {key}, "max_results": {experimentMLflowHistoryPage}}
	seen := map[string]struct{}{}
	for range experimentMLflowMaxPages {
		var page struct {
			Metrics       []experimentMLflowPoint `json:"metrics"`
			NextPageToken string                  `json:"next_page_token"`
		}
		if err := m.call(ctx, "metrics/get-history", query, nil, &page); err != nil {
			return nil, err
		}
		points = append(points, page.Metrics...)
		if page.NextPageToken == "" {
			return points, nil
		}
		if _, repeated := seen[page.NextPageToken]; repeated {
			return nil, experimentRecordUnknown("MLflow returned a repeated token for the metric history")
		}
		seen[page.NextPageToken] = struct{}{}
		query.Set("page_token", page.NextPageToken)
	}
	return nil, experimentRecordUnknown(fmt.Sprintf("MLflow did not finish the metric history within %d pages", experimentMLflowMaxPages))
}

func experimentReadingsOf(histories [][]experimentMLflowPoint) ([]experimentRecordPoint, error) {
	type slot struct{ at, step int64 }
	readings := map[slot]*experimentRecordPoint{}
	for index, points := range histories {
		key := experimentRecordMetrics[index]
		for _, point := range points {
			if point.Timestamp == nil || point.Step == nil || *point.Timestamp < -experimentMLflowLastMS || *point.Timestamp > experimentMLflowLastMS {
				return nil, experimentMLflowShape("metrics/get-history")
			}
			at := slot{*point.Timestamp, *point.Step}
			where := fmt.Sprintf("%s at %s step %d", key, experimentRecordTime(at.at).Format(time.RFC3339Nano), at.step)
			value, finite, err := experimentMLflowValue(point.Value)
			switch {
			case err != nil:
				return nil, experimentMLflowShape("metrics/get-history")
			case !finite:
				return nil, experimentRecordUnknown(fmt.Sprintf("MLflow holds a value that is not a finite number: %s is %s", where, point.Value))
			}
			reading := readings[at]
			if reading == nil {
				reading = &experimentRecordPoint{at: at.at, step: at.step, values: make([]*float64, len(experimentRecordMetrics))}
				readings[at] = reading
			}
			if recorded := reading.values[index]; recorded != nil && *recorded != value {
				return nil, experimentRecordUnknown(fmt.Sprintf("MLflow holds two values of %s: %v and %v", where, *recorded, value))
			}
			reading.values[index] = &value
		}
	}
	ordered := make([]experimentRecordPoint, 0, len(readings))
	for _, reading := range readings {
		ordered = append(ordered, *reading)
	}
	slices.SortFunc(ordered, func(a, b experimentRecordPoint) int {
		return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.step, b.step))
	})
	return ordered, nil
}

func experimentMLflowValue(raw json.RawMessage) (float64, bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return 0, false, err
	}
	switch value := value.(type) {
	case json.Number:
		number, _ := strconv.ParseFloat(value.String(), 64)
		return number, !math.IsInf(number, 0) && !math.IsNaN(number), nil
	case string:
		return 0, false, nil
	default:
		return 0, false, errors.New("not a number")
	}
}

func experimentRecordTime(ms int64) time.Time {
	return time.UnixMilli(ms).UTC()
}

func experimentRecordInWindow(points []experimentRecordPoint, from, to time.Time) ([]experimentRecordReadingRead, *time.Time, error) {
	fromMS, toMS := experimentMilliBound(from).UnixMilli(), experimentMilliBound(to).UnixMilli()
	readings := []experimentRecordReadingRead{}
	var newest, before *int64
	for _, point := range points {
		switch {
		case point.at >= toMS:
			continue
		case point.at >= fromMS:
			readings = append(readings, experimentRecordReadingRead{At: experimentRecordTime(point.at), Step: point.step, Values: experimentRecordValuesOf(point.values)})
			if newest == nil || point.at > *newest {
				newest = &point.at
			}
		case before == nil || point.at > *before:
			before = &point.at
		}
	}
	switch {
	case newest != nil:
		version := experimentRecordTime(*newest)
		return readings, &version, nil
	case before == nil:
		return nil, nil, experimentRecordUnknown("MLflow's run holds no reading of the six keys before the window's end")
	default:
		return nil, nil, experimentRecordUnknown("MLflow's run holds no reading of the six keys in the window; its newest before the window is at " +
			experimentRecordTime(*before).Format(time.RFC3339Nano))
	}
}
