package main

import (
	"context"
	"errors"
	"flag"
	"strings"
	"time"
)

const buildShadowDescription = `Checks the bot's stage-mode groups on the build service.
Not built yet: the v166 check is written test first.`

func buildShadowCommand() subcommand {
	command := newSubcommand("build-shadow", buildShadowDescription, collectBuildShadow, checkBuildShadow)
	command.flags = func(fs *flag.FlagSet, o *options) {
		buildManagerFlags(fs, o)
		fs.StringVar(&o.shadowGroup, "group", "", "the staging commit of the group of the largest size")
		fs.StringVar(&o.shadowPlanted, "planted", "", "the staging commit of the group with the planted break")
		fs.Var((*stringsFlag)(&o.trainRuns), "train-run", "the gs:// URL of a run-record.json of the train's full run")
		fs.StringVar(&o.shadowIssue, "issue", "INFRA-7964", "the Dispatch issue whose comment names the planted break")
		fs.StringVar(&o.objects, "objects", "", "the gs:// prefix of the Job objects")
		fs.StringVar(&o.queryDir, "query-dir", "", "directory of the bazel queries of //...")
		fs.StringVar(&o.refPrefix, "ref-prefix", "", "branch prefix of the build tester")
	}
	command.decodeReplay = decodeBuildReplay[buildShadowRecord]
	return failingFirst(command)
}

// stringsFlag is a flag given once for each value.
type stringsFlag []string

func (f *stringsFlag) String() string { return strings.Join(*f, ",") }

func (f *stringsFlag) Set(value string) error {
	*f = append(*f, value)
	return nil
}

// shadowStaging is a staging as the build-service readers read it, with the members that left it
// and the bot's group it stages.
type shadowStaging struct {
	buildStaging
	GroupID string                `json:"group_id"`
	Left    []dispatchStagingLeft `json:"left"`
}

// shadowGroup is a group of the bot as Dispatch's groups give it.
type shadowGroup struct {
	ID      string        `json:"id"`
	PassAt  time.Time     `json:"pass_at"`
	Mode    string        `json:"mode,omitempty"`
	Size    *int          `json:"size,omitempty"`
	Members []goalMember  `json:"members"`
	LeftOut []goalLeftOut `json:"left_out"`
}

type shadowCheckRun struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	HeadSHA    string    `json:"head_sha"`
	StartedAt  time.Time `json:"started_at"`
	ExternalID *string   `json:"external_id,omitempty"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

type shadowWindowRun struct {
	ID         int64   `json:"id"`
	Path       string  `json:"path"`
	HeadBranch *string `json:"head_branch"`
}

// shadowFailedTarget is a target of a part's failed-targets.json as build-shadow keeps it.
type shadowFailedTarget struct {
	Label   string   `json:"label"`
	Status  string   `json:"status"`
	Records []string `json:"records,omitempty"`
}

// shadowComment is a Dispatch comment: its issue, its times, its author and its body.
type shadowComment struct {
	ID        string       `json:"id"`
	IssueKey  *string      `json:"issue_key"`
	CreatedAt time.Time    `json:"created_at"`
	EditedAt  *time.Time   `json:"edited_at"`
	DeletedAt *time.Time   `json:"deleted_at"`
	Author    shadowAuthor `json:"author"`
	Body      string       `json:"body"`
}

// shadowAuthor is the actor that wrote a comment. Dispatch leaves proven out when it is false.
type shadowAuthor struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Proven bool   `json:"proven" strict:"optional"`
}

type buildShadowRecord struct {
	Repo string `json:"repo"`
}

func utcDay(at time.Time) time.Time { return at.UTC().Truncate(24 * time.Hour) }

func collectBuildShadow(_ context.Context, _ *apiClient, _ options, _ *buildShadowRecord) error {
	return errors.New("build-shadow v166 reads nothing yet")
}

func checkBuildShadow(_ *buildShadowRecord, _ options) result {
	var out result
	out.unread("build-shadow v166 judges nothing yet")
	return out
}
