package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/policyfile"
)

const policyRoute = "/v1/policy"
const policyChangesRoute = policyRoute + "/changes"

func cmdPolicy(verb string, args []string, stdout, stderr io.Writer) int {
	form := "policy " + verb
	flags := newFlagSet(form, stderr)
	var revision *int64
	var values map[string]bool
	if verb == "export" {
		revision = flags.Int64("revision", 0, "export this revision instead of the current revision")
		values = map[string]bool{"revision": true}
	}
	flagArgs, positional := splitArgs(args, values)
	if err := flags.Parse(flagArgs); err != nil {
		return exitUsage(err)
	}
	var id uuid.UUID
	var body []byte
	method, path := http.MethodGet, policyRoute
	switch verb {
	case "propose", "apply":
		if len(positional) != 1 {
			fmt.Fprintf(stderr, "agent-secrets %s: name one policy file\n", form)
			return exitUsageError
		}
		via := "command"
		if verb == "apply" {
			via = "file"
		}
		var err error
		body, err = policySubmission(positional[0], via)
		if err != nil {
			fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
			return 1
		}
		method, path = http.MethodPost, policyChangesRoute
	case "export":
		if len(positional) != 0 {
			return refuseUnexpectedArgument(stderr, form)
		}
		if flags.NFlag() != 0 {
			if *revision <= 0 {
				fmt.Fprintf(stderr, "agent-secrets %s: --revision must be a positive revision number\n", form)
				return exitUsageError
			}
			path += "/revisions/" + strconv.FormatInt(*revision, 10)
		}
	case "status", "withdraw":
		var err error
		if len(positional) == 1 {
			id, err = uuid.Parse(positional[0])
		}
		if err != nil || id == uuid.Nil {
			fmt.Fprintf(stderr, "agent-secrets %s: give one policy change UUID (the argument is not printed)\n", form)
			return exitUsageError
		}
		path = policyChangesRoute + "/" + id.String()
		if verb == "withdraw" {
			method, path = http.MethodPost, path+"/withdraw"
		}
	}
	base, signer, err := machineContext()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
		return 1
	}
	c := newClient(base)
	raw, err := c.doProof(context.Background(), signer, method, path, body)
	if err != nil {
		printPolicyProblems(stderr, base, err)
		return operatorFail(stderr, form, brokerSource(base), signer.failure, err)
	}
	switch verb {
	case "export":
		file, err := policyfile.Decode(bytes.NewReader(raw))
		if err != nil || file.Revision == "" {
			fmt.Fprintf(stderr, "agent-secrets %s: the broker did not return a policy export\n", form)
			return 1
		}
		if _, err := stdout.Write(raw); err != nil {
			fmt.Fprintf(stderr, "agent-secrets %s: write policy file: %v\n", form, err)
			return 1
		}
	case "withdraw":
		fmt.Fprintf(stdout, "withdrawn %s\n", id)
	default:
		var change struct {
			State      string `json:"state"`
			ConfirmURL string `json:"confirm_url"`
			// The dry run's scope section and its count of cases it could not compare. This
			// command prints only what a person must read before they open the page: which
			// profiles reach more, which it could not tell about, and how many cases went
			// uncompared. The page the confirmation happens on shows the rest.
			Report struct {
				Scopes []struct {
					Profile      string   `json:"profile"`
					Credential   string   `json:"credential"`
					Wider        []string `json:"wider"`
					BeforeUnread string   `json:"before_unread"`
					AfterUnread  string   `json:"after_unread"`
				} `json:"profile_scopes"`
				Unproxied []struct {
					Profile     string   `json:"profile"`
					Credential  string   `json:"credential"`
					HandedOver  []string `json:"handed_over"`
					NotEnforced []struct {
						Policy string `json:"policy"`
					} `json:"not_enforced"`
				} `json:"unproxied_profiles"`
				Counts struct {
					NotCompared struct {
						Count int `json:"count"`
						Names int `json:"names"`
					} `json:"not_compared"`
				} `json:"counts"`
			} `json:"report"`
		}
		if err := c.decode(raw, &change, "read the policy change"); err != nil {
			fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
			return 1
		}
		if verb == "status" {
			fmt.Fprintln(stdout, base.Words(change.State))
		}
		for _, scope := range change.Report.Scopes {
			for _, says := range scope.Wider {
				fmt.Fprintln(stdout, base.Words("widens "+scope.Profile+" ("+scope.Credential+"): "+says))
			}
			if scope.BeforeUnread != "" || scope.AfterUnread != "" {
				fmt.Fprintln(stdout, base.Words("unread "+scope.Profile+" ("+scope.Credential+"): this report cannot say whether it reaches more; read its reason on the page"))
			}
		}
		for _, profile := range change.Report.Unproxied {
			line := "hands its token out: " + profile.Profile + " (" + profile.Credential + ")"
			for _, how := range profile.HandedOver {
				line += "; " + how
			}
			for _, policy := range profile.NotEnforced {
				line += "; " + policy.Policy + " limits none of its requests"
			}
			fmt.Fprintln(stdout, base.Words(line))
		}
		if n, m := change.Report.Counts.NotCompared.Count, change.Report.Counts.NotCompared.Names; n > 0 {
			if m > 0 {
				fmt.Fprintf(stdout, "not compared: %d case(s) of %d name(s); this report may miss a loss or a gain of access\n", n, m)
			} else {
				fmt.Fprintf(stdout, "not compared: %d case(s); this report may miss a loss or a gain of access\n", n)
			}
		}
		if change.State == "pending" {
			if change.ConfirmURL == "" {
				fmt.Fprintf(stderr, "agent-secrets %s: the broker did not return a confirmation URL\n", form)
				return 1
			}
			if !cipheraddr.New(change.ConfirmURL).Clean() {
				fmt.Fprintf(stderr, "agent-secrets %s: the broker returned an unsafe confirmation URL (not printed)\n", form)
				return 1
			}
			fmt.Fprintln(stdout, base.Words(change.ConfirmURL))
		} else if verb != "status" || change.State == "" {
			fmt.Fprintf(stderr, "agent-secrets %s: the broker did not return a pending proposal\n", form)
			return 1
		}
	}
	return 0
}

func policySubmission(name, via string) ([]byte, error) {
	r, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	f, err := policyfile.Decode(r)
	if err != nil {
		return nil, err
	}
	f.Revision = ""
	return json.Marshal(policyfile.Submission{File: f, Via: via})
}

// allowed names the policy fields a form still takes.
func gitHubAppPolicyFlag(flags *flagSet, allowed ...string) error {
	var tag string
	flags.Visit(func(f *flag.Flag) {
		key := f.Name
		if key == "project" {
			key = "dispatch-project"
		}
		if tag != "" || !policyfile.IsGitHubAppPolicyTag(key) || slices.Contains(allowed, f.Name) {
			return
		}
		tag = f.Name
	})
	if tag != "" {
		return usageErr{fmt.Errorf("--%s is a GitHub App policy field; use agent-secrets policy propose", tag)}
	}
	return nil
}

// printPolicyProblems prints each item a validation refused, before the refusal's own line: the
// broker names the row and the rule in its problems member, and a reader who is told only
// profile-invalid cannot tell which row of their file to fix. Each field goes through the
// address's words, as every other answer of the broker does, and the broker puts no value of the
// file in one.
func printPolicyProblems(stderr io.Writer, base cipheraddr.Address, err error) {
	var broker *apiError
	if !errors.As(err, &broker) {
		return
	}
	for _, p := range broker.Problems {
		fmt.Fprintf(stderr, "  %s: %s: %s\n", base.Words(p.Item), base.Words(p.Reason), base.Words(p.Detail))
	}
}
