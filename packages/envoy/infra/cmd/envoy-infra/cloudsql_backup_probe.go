package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	backupProbeMessage   = "broker Cloud SQL backup probe"
	backupProbeTimeout   = 30 * time.Second
	backupProbePageLimit = 100
	backupProbeBodyLimit = 1 << 20
)

var (
	backupProbeProject  = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	backupProbeInstance = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	backupProbeToken    = regexp.MustCompile(`^[A-Za-z0-9._~+/-]+=*$`)
)

type cloudSQLBackupProbe struct {
	client                *http.Client
	metadataURL, endpoint string
	now                   func() time.Time
}

type cloudSQLBackupResult struct {
	Message string `json:"message"`
	Result  string `json:"result"`
	Stage   string `json:"stage,omitempty"`
}

type cloudSQLBackupRun struct {
	Kind, ID, Instance, Type, Status, EndTime, SelfLink string
}

func newCloudSQLBackupProbe() cloudSQLBackupProbe {
	return cloudSQLBackupProbe{
		client: &http.Client{
			Transport: &http.Transport{
				DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
				TLSHandshakeTimeout: 5 * time.Second,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		metadataURL: "http://169.254.169.254/computeMetadata/v1/instance/service-accounts/default/token",
		endpoint:    "https://sqladmin.googleapis.com",
		now:         time.Now,
	}
}

func cloudSQLBackupProbeUsage(w io.Writer) {
	stderrf(w, "usage: envoy-infra cloudsql-backup-probe --project PROJECT --instance INSTANCE --backup-start-time HH:MM\n")
}

func (p cloudSQLBackupProbe) run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("cloudsql-backup-probe", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	project := flags.String("project", "", "Cloud SQL project ID")
	instance := flags.String("instance", "", "Cloud SQL instance name")
	start := flags.String("backup-start-time", "", "UTC backup window start")
	flagErr := flags.Parse(args)
	if flagErr == flag.ErrHelp {
		cloudSQLBackupProbeUsage(stderr)
		return 0
	}

	var result cloudSQLBackupResult
	var code int
	window, timeErr := time.Parse("15:04", *start)
	if flagErr != nil || flags.NArg() != 0 || !backupProbeProject.MatchString(*project) ||
		!backupProbeInstance.MatchString(*instance) || timeErr != nil || window.Format("15:04") != *start {
		result, code = cloudSQLBackupResult{Result: "unknown", Stage: "configuration"}, 2
	} else {
		ctx, cancel := context.WithTimeout(ctx, backupProbeTimeout)
		defer cancel()
		result = p.check(ctx, *project, *instance, window)
		if result.Result == "unknown" {
			code = 1
		}
	}
	result.Message = backupProbeMessage
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		stderrf(stderr, "envoy-infra cloudsql-backup-probe: could not write result\n")
		return 1
	}
	return code
}

func (p cloudSQLBackupProbe) check(ctx context.Context, project, instance string, window time.Time) cloudSQLBackupResult {
	var credentials struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
	}
	if stage := p.get(ctx, p.metadataURL, "Metadata-Flavor", "Google", &credentials); stage != "" ||
		!backupProbeToken.MatchString(credentials.AccessToken) || !strings.EqualFold(credentials.TokenType, "Bearer") {
		return cloudSQLBackupResult{Result: "unknown", Stage: "credentials"}
	}
	now := p.now().UTC()
	path := "/projects/" + project + "/instances/" + instance + "/backupRuns"
	query := url.Values{
		"maxResults": {"100"},
		"fields":     {"kind,items(kind,id,instance,type,status,endTime,selfLink),nextPageToken"},
	}
	seen := make(map[string]struct{})
	recent := false
	for range backupProbePageLimit {
		var page struct {
			Kind          string
			Items         json.RawMessage
			NextPageToken json.RawMessage
			Error         json.RawMessage
		}
		stage := p.get(ctx, p.endpoint+"/v1"+path+"?"+query.Encode(), "Authorization", "Bearer "+credentials.AccessToken, &page)
		if stage != "" {
			return cloudSQLBackupResult{Result: "unknown", Stage: stage}
		}
		var runs []cloudSQLBackupRun
		var next string
		if page.Kind != "sql#backupRunsList" || page.Error != nil ||
			(page.Items != nil && (json.Unmarshal(page.Items, &runs) != nil || runs == nil)) ||
			(page.NextPageToken != nil && (page.NextPageToken[0] != '"' || json.Unmarshal(page.NextPageToken, &next) != nil)) {
			return cloudSQLBackupResult{Result: "unknown", Stage: "response"}
		}
		for _, run := range runs {
			qualifies, valid := run.recentAutomated(path, instance, now)
			if !valid {
				return cloudSQLBackupResult{Result: "unknown", Stage: "response"}
			}
			recent = recent || qualifies
		}
		if next == "" {
			if recent {
				return cloudSQLBackupResult{Result: "ok"}
			}
			start := time.Date(now.Year(), now.Month(), now.Day(), window.Hour(), window.Minute(), 0, 0, time.UTC)
			if start.After(now) {
				start = start.Add(-24 * time.Hour)
			}
			if now.Sub(start) < 5*time.Hour {
				return cloudSQLBackupResult{Result: "not_due"}
			}
			return cloudSQLBackupResult{Result: "missing"}
		}
		if _, repeated := seen[next]; repeated {
			break
		}
		seen[next] = struct{}{}
		query.Set("pageToken", next)
	}
	return cloudSQLBackupResult{Result: "unknown", Stage: "pagination"}
}

func (r cloudSQLBackupRun) recentAutomated(path, instance string, now time.Time) (qualifies, valid bool) {
	if r.Kind != "sql#backupRun" || r.ID == "" || r.Instance != instance {
		return false, false
	}
	if r.SelfLink != "" {
		link, err := url.Parse(r.SelfLink)
		if err != nil || !strings.HasSuffix(link.Path, path+"/"+r.ID) {
			return false, false
		}
	}
	switch r.Type {
	case "AUTOMATED", "ON_DEMAND", "FINAL":
	default:
		return false, false
	}
	switch r.Status {
	case "SUCCESSFUL", "ENQUEUED", "OVERDUE", "RUNNING", "FAILED", "SKIPPED", "DELETION_PENDING", "DELETION_FAILED", "DELETED":
	default:
		return false, false
	}
	if r.EndTime == "" {
		return false, r.Status != "SUCCESSFUL"
	}
	end, err := time.Parse(time.RFC3339Nano, r.EndTime)
	if err != nil || end.After(now) {
		return false, false
	}
	return r.Type == "AUTOMATED" && r.Status == "SUCCESSFUL" && end.After(now.Add(-24*time.Hour)), true
}

func (p cloudSQLBackupProbe) get(ctx context.Context, target, header, value string, result any) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "list"
	}
	req.Header.Set(header, value)
	response, err := p.client.Do(req)
	if err != nil {
		return "list"
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || (header == "Metadata-Flavor" && response.Header.Get(header) != value) {
		return "list"
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, backupProbeBodyLimit+1))
	if err != nil || len(body) > backupProbeBodyLimit || json.Unmarshal(body, result) != nil {
		return "response"
	}
	return ""
}
