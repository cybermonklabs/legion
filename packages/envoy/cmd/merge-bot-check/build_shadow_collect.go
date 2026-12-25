package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
)

func collectBuildShadow(ctx context.Context, c *apiClient, o options, r *buildShadowRecord) error {
	r.Repo = o.repo
	since, _ := time.Parse(time.RFC3339, o.shadowSince)
	until, _ := time.Parse(time.RFC3339, o.shadowUntil)
	r.Since, r.Until = since.UTC(), until.UTC()
	r.Baseline.Name = filepath.Base(o.baseline)
	runs, err := readBaselineRuns(o.baseline)
	if err != nil {
		return err
	}
	r.Baseline.Runs = runs
	for _, input := range []struct {
		path string
		into any
	}{{o.trainRecords, &r.Train}, {o.outbound, &r.Outbound}, {o.shadowReport, &r.Report}, {o.judgment, &r.Judgment}} {
		if input.path == "" {
			continue
		}
		b, err := os.ReadFile(input.path)
		if err == nil {
			err = json.Unmarshal(b, input.into)
		}
		if err != nil {
			return fmt.Errorf("cannot read %s: %w", input.path, err)
		}
	}
	r.Stagings = []shadowStaging{}
	seen := map[string]bool{}
	for day := r.Since.Truncate(24 * time.Hour); !day.After(r.Until); day = day.Add(24 * time.Hour) {
		var page struct {
			Stagings []shadowStaging `json:"stagings"`
		}
		if err := c.dispatchGet(ctx, "staging", o.repo, day.Format(time.DateOnly), &page); err != nil {
			return err
		}
		for _, st := range page.Stagings {
			if st.shadow() && !seen[st.ID] {
				seen[st.ID] = true
				r.Stagings = append(r.Stagings, st)
			}
		}
	}
	for i := range r.Stagings {
		st := &r.Stagings[i]
		if !st.ended() {
			continue
		}
		if st.Results, err = c.fullRunResults(ctx, st.Pushes[len(st.Pushes)-1].Build.Result.Parts); err != nil {
			return err
		}
	}
	if err := c.shadowActivity(ctx, r); err != nil {
		return err
	}
	r.CheckRuns = map[string][]writerCheckRun{}
	for _, head := range shadowHeads(r, r.Stagings) {
		path := "/repos/" + o.repo + "/commits/" + url.PathEscape(head) + "/check-runs?" +
			url.Values{"check_name": {checknames.MergeBotCheck}, "app_id": {strconv.FormatInt(legionAppID, 10)}, "filter": {"all"}}.Encode()
		runs, err := pageList[writerCheckRun](ctx, c, path, "check_runs")
		if err != nil {
			return err
		}
		if runs == nil {
			runs = []writerCheckRun{}
		}
		r.CheckRuns[head] = runs
	}
	if r.Report == nil {
		return nil
	}
	return c.shadowPlanted(ctx, o.repo, r)
}

func readBaselineRuns(path string) ([]baselineRun, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	runs := []baselineRun{}
	decoder := json.NewDecoder(f)
	for {
		var page struct {
			Runs []baselineRun `json:"workflow_runs"`
		}
		switch err := decoder.Decode(&page); {
		case errors.Is(err, io.EOF):
			return runs, nil
		case err != nil:
			return nil, fmt.Errorf("%s: not a list of GitHub's workflow runs: %w", path, err)
		case page.Runs == nil:
			return nil, fmt.Errorf("%s: a page holds no workflow_runs", path)
		}
		runs = append(runs, page.Runs...)
	}
}

func (c *apiClient) fullRunResults(ctx context.Context, parts []shadowPart) (map[string]string, error) {
	results := map[string]string{}
	for _, part := range parts {
		i := slices.IndexFunc(part.Objects, func(object shadowObject) bool { return object.Name == "bep.json" })
		if i < 0 {
			return nil, fmt.Errorf("part %s of a full run names no bep.json", part.Job)
		}
		bucket := os.Getenv("STORAGE_BUCKET")
		if bucket == "" {
			return nil, errors.New("STORAGE_BUCKET names no bucket for the build service's objects")
		}
		name := "out/legion/" + part.Job + "/bep.json"
		b, err := c.storageObject(ctx, bucket, name, part.Objects[i])
		if err == nil {
			err = bepTestSummaries(b, results)
		}
		if err != nil {
			return nil, fmt.Errorf("gs://%s/%s: %w", bucket, name, err)
		}
	}
	return results, nil
}

func (c *apiClient) storageObject(ctx context.Context, bucket, name string, object shadowObject) ([]byte, error) {
	api := strings.TrimRight(cmp.Or(os.Getenv("STORAGE_API"), "https://storage.googleapis.com/storage/v1"), "/")
	u := api + "/b/" + url.PathEscape(bucket) + "/o/" + url.PathEscape(name) + "?" + url.Values{"alt": {"media"}, "generation": {object.Generation.String()}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, errors.New("the Cloud Storage URL is invalid")
	}
	if token := os.Getenv("STORAGE_TOKEN"); token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, inputLimit+1))
	if err != nil || len(b) > inputLimit {
		return nil, errors.New("response unreadable")
	}
	if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != object.SHA256 {
		return nil, fmt.Errorf("generation %s has SHA-256 %x, not the recorded %s", object.Generation, sum, object.SHA256)
	}
	return b, nil
}

func bepTestSummaries(b []byte, into map[string]string) error {
	decoder := json.NewDecoder(bytes.NewReader(b))
	for {
		var event struct {
			ID struct {
				TestSummary *struct {
					Label string `json:"label"`
				} `json:"testSummary"`
			} `json:"id"`
			TestSummary struct {
				OverallStatus string `json:"overallStatus"`
			} `json:"testSummary"`
		}
		switch err := decoder.Decode(&event); {
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		case event.ID.TestSummary == nil:
			continue
		}
		label, status := event.ID.TestSummary.Label, cmp.Or(event.TestSummary.OverallStatus, "NO_STATUS")
		if held, twice := into[label]; twice && held != status {
			return fmt.Errorf("%s reads %s in one part and %s in another", label, held, status)
		}
		into[label] = status
	}
}

func (c *apiClient) shadowActivity(ctx context.Context, r *buildShadowRecord) error {
	r.RefPushes = []shadowRefPush{}
	for next := "/repos/" + r.Repo + "/activity?per_page=100"; next != ""; {
		b, headers, err := c.request(ctx, http.MethodGet, next, nil)
		if err != nil {
			return err
		}
		var page []shadowRefPush
		if err := json.Unmarshal(b, &page); err != nil || page == nil {
			return errors.New("GitHub's activity log: invalid page")
		}
		if next, err = nextLink(headers.Get("Link"), c.github); err != nil {
			return err
		}
		for _, p := range page {
			if strings.HasPrefix(p.Ref, "refs/heads/"+shadowRefPrefix) && !p.Timestamp.Before(r.Since) && !p.Timestamp.After(r.Until) {
				r.RefPushes = append(r.RefPushes, p)
			}
		}
		if len(page) == 0 || page[len(page)-1].Timestamp.Before(r.Since) {
			return nil
		}
	}
	return nil
}

func (c *apiClient) shadowPlanted(ctx context.Context, repo string, r *buildShadowRecord) error {
	r.Planted, r.MainCommits = []plantedPull{}, []shadowCommit{}
	for _, number := range r.Report.Planted {
		var pull plantedPull
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &pull); err != nil {
			return err
		}
		files, err := pageList[changedFile](ctx, c, fmt.Sprintf("/repos/%s/pulls/%d/files", repo, number), "")
		if err != nil {
			return err
		}
		if files == nil {
			files = []changedFile{}
		}
		pull.Files = files
		r.Planted = append(r.Planted, pull)
	}
	if len(r.Planted) == 0 {
		return nil
	}
	listed, err := pageList[struct {
		SHA string `json:"sha"`
	}](ctx, c, "/repos/"+repo+"/commits?"+url.Values{"sha": {"main"}, "since": {r.Since.Format(time.RFC3339)}, "until": {r.Until.Format(time.RFC3339)}}.Encode(), "")
	if err != nil {
		return err
	}
	for _, commit := range listed {
		var read shadowCommit
		if err := c.get(ctx, "/repos/"+repo+"/commits/"+url.PathEscape(commit.SHA), &read); err != nil {
			return err
		}
		if read.Files == nil {
			read.Files = []changedFile{}
		}
		r.MainCommits = append(r.MainCommits, read)
	}
	return nil
}
