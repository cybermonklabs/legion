package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"time"
)

type options struct {
	repo, fromFile, record, githubAPI, day, from, sha, base, head, fault string
	run, self                                                            int64
	days, layers                                                         int
	layersGiven                                                          bool
	attempt                                                              int
	members                                                              []causeMember
	staging                                                              bool
	refPrefix, since, until                                              string
	sharedCache                                                          string
	stagingChecks                                                        []string
	checkWait                                                            time.Duration
	githubTokenCommand                                                   string
	mainRef                                                              string
	sourceManifest                                                       string
	profile                                                              string
	before                                                               string
	actions                                                              *stagingConfig
	buildStep, mainRecordWorkflow                                        string
	mainCacheWorkflow, mainCacheJob                                      string
	forbidJob                                                            string
	branch                                                               string
	botLogin                                                             string
	botUserID                                                            int64
	requiredSet                                                          requiredSetTarget
	stackTarget                                                          githubStackTarget
	writer                                                               writerTarget
	verdictTime                                                          verdictTimeTarget
	buildRun, objects, queryFile, queryRun                               string
	cacheFirst, cacheSecond, cacheTarget                                 string
	cluster, project, namespace, principal                               string
	foreignJob, ownJob, ownJobToCancel                                   string
	jobPrefix                                                            string
	session                                                              string
	recordIssue, recordArtifact                                          string
	queryDir                                                             string
	shadowGroup, shadowPlanted, shadowIssue                              string
	shadowGroupStaging, shadowPlantedStaging                             string
	trainRuns                                                            []string
	live                                                                 bool
	command                                                              commandRunner
}

var stagedBranchSuffix = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)

// isStagingBranch reports whether branch is <prefix><staging UUIDv7>/<push n>.
func isStagingBranch(branch, prefix string) bool {
	suffix, found := strings.CutPrefix(branch, prefix)
	return prefix != "" && found && stagedBranchSuffix.MatchString(suffix)
}

func validStagingPrefix(prefix string) bool {
	return !strings.HasPrefix(prefix, "refs/heads/") && strings.HasSuffix(prefix, "/") &&
		!strings.ContainsAny(prefix, " \t\r\n*?[]+!\\")
}

// replayRepo refuses a replay whose --repo names another repository than the record's: the
// record wins, and a flag that contradicts it leaves the replay unreadable rather than judging
// one repository's evidence as another's.
func replayRepo(recorded string, o options) error {
	if o.fromFile == "" || o.repo == "" || strings.EqualFold(o.repo, recorded) {
		return nil
	}
	return fmt.Errorf("--repo=%q differs from recorded %q", o.repo, recorded)
}

func actionsConfigFlag(fs *flag.FlagSet, o *options) {
	fs.Func("actions-config", "JSON file with the workflow, job and step names of the recorded runs; each must be the merge bot's own name", func(path string) error {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var actions *stagingConfig
		if err := json.Unmarshal(data, &actions); err != nil {
			return err
		}
		if actions == nil {
			return fmt.Errorf("%s does not contain Actions settings", path)
		}
		o.actions = actions
		if faults := o.actions.botNameFaults(); len(faults) > 0 {
			return errors.New(strings.Join(faults, "; "))
		}
		return nil
	})
}

func actionsForReplay(recorded, supplied *stagingConfig) (*stagingConfig, error) {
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

func replayFlagSelector(recorded *string, fs *flag.FlagSet, name string) error {
	if !suppliedFlag(fs, name) {
		return nil
	}
	supplied := fs.Lookup(name).Value.String()
	if *recorded != "" && supplied != *recorded {
		return fmt.Errorf("--%s %q differs from the recorded %s %q", name, supplied, strings.ReplaceAll(name, "-", " "), *recorded)
	}
	*recorded = supplied
	return nil
}

func isWorkflowFilename(name string) bool {
	return strings.TrimSpace(name) == name && !strings.ContainsAny(name, "/\\") &&
		(strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml"))
}

func actionsEvidence(actions *stagingConfig) error {
	switch {
	case actions == nil:
		return fmt.Errorf("no Actions settings for this evidence; supply --actions-config")
	case !isWorkflowFilename(actions.Workflow):
		return fmt.Errorf("--actions-config workflow %q must be a .yml or .yaml filename under .github/workflows", actions.Workflow)
	case strings.TrimSpace(actions.SingleJob) == "" && strings.TrimSpace(actions.VerdictJob) == "":
		return fmt.Errorf("--actions-config must name singleJob or verdictJob")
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
	untouchedCommand(),
	verdictTimeCommand(),
	buildRunCommand(),
	groupTargetsCommand(),
	ownJobsCommand(),
	buildTimeCommand(),
	buildShadowCommand(),
}
