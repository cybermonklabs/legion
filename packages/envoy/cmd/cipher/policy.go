package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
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
		}
		if err := c.decode(raw, &change, "read the policy change"); err != nil {
			fmt.Fprintf(stderr, "agent-secrets %s: %v\n", form, err)
			return 1
		}
		if verb == "status" {
			fmt.Fprintln(stdout, base.Words(change.State))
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

func gitHubAppPolicyFlag(flags *flagSet) error {
	var tag string
	flags.Visit(func(f *flag.Flag) {
		key := f.Name
		if key == "project" {
			key = "dispatch-project"
		}
		if tag == "" && policyfile.IsGitHubAppPolicyTag(key) {
			tag = f.Name
		}
	})
	if tag != "" {
		return usageErr{fmt.Errorf("--%s is a GitHub App policy field; use agent-secrets policy propose", tag)}
	}
	return nil
}
