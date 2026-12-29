package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const (
	cutoverRulesetID int64 = 12331919
	legionAppID      int64 = 5341240
)

type options struct {
	repo, fromFile, record, githubAPI, day, from, sha, base, head, fault string
	run, self                                                            int64
	days, layers                                                         int
	attempt                                                              int
	members                                                              []causeMember
	staging                                                              bool
	refPrefix, since, until                                              string
	githubTokenCommand                                                   string
	jobMinutesFile                                                       string
	mainRef                                                              string
	sourceManifest                                                       string
	profile                                                              string
	before                                                               string
	beforeTaken                                                          string
	rollbackStarted                                                      string
	actions                                                              *mergebot.StagingConfig
	buildStep, mainRecordWorkflow                                        string
	mainCacheWorkflow, mainCacheJob, checkName                           string
	forbidJob                                                            string
	requiredSet                                                          requiredSetTarget
}

func actionsConfigFlag(fs *flag.FlagSet, o *options) {
	fs.Func("actions-config", "JSON file with the workflow, job and step names of the recorded runs", func(path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &o.actions); err != nil {
			return err
		}
		if o.actions == nil {
			return fmt.Errorf("%s does not contain Actions settings", path)
		}
		return nil
	})
}

func actionsForReplay(recorded, supplied *mergebot.StagingConfig) (*mergebot.StagingConfig, error) {
	if recorded != nil && supplied != nil && !reflect.DeepEqual(recorded, supplied) {
		return recorded, fmt.Errorf("--actions-config differs from the recorded Actions settings")
	}
	if recorded != nil {
		return recorded, nil
	}
	return supplied, nil
}

func replaySelector(recorded, supplied, flag string) (string, error) {
	if recorded != "" {
		if supplied != "" && supplied != recorded {
			return recorded, fmt.Errorf("%s %q differs from the recorded %s %q", flag, supplied, strings.TrimPrefix(flag, "--"), recorded)
		}
		return recorded, nil
	}
	return supplied, nil
}

func isWorkflowFilename(name string) bool {
	return strings.TrimSpace(name) == name && !strings.ContainsAny(name, "/\\") &&
		(strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml"))
}

func actionsEvidence(actions *mergebot.StagingConfig) error {
	switch {
	case actions == nil:
		return fmt.Errorf("no Actions settings for this evidence; supply --actions-config")
	case !isWorkflowFilename(actions.Workflow):
		return fmt.Errorf("--actions-config workflow %q must be a .yml or .yaml filename under .github/workflows", actions.Workflow)
	case strings.TrimSpace(actions.SingleJob) == "" && strings.TrimSpace(actions.VerdictJob) == "":
		return fmt.Errorf("--actions-config must name singleJob or verdictJob")
	case actions.ReportJob != "" && (actions.ReportJob == actions.SingleJob || actions.ReportJob == actions.VerdictJob):
		return fmt.Errorf("--actions-config reportJob %q cannot name the single job or the verdict job", actions.ReportJob)
	case actions.ReportJob != "" && actions.ReportJob == actions.ExemptJob:
		// An exempt job must complete and leave the run green; a run that failed in the report job
		// alone lands the staging. One name under both readings lands a failed exempt job.
		return fmt.Errorf("--actions-config reportJob %q cannot name the exempt job", actions.ReportJob)
	}
	return nil
}

func workflowPath(name string) string { return ".github/workflows/" + name }

var subcommands = []subcommand{
	requiredSetCommand(),
	stagingCommand(),
	causeCommand(),
	githubStackCommand(),
	writerCommand(),
	failingFirst(goalCommand()),
	failingFirst(privateNamesCommand()),
	untouchedCommand(),
	verdictTimeCommand(),
}
