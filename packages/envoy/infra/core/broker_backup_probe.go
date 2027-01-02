package core

import (
	"errors"
	"flag"
	"io"
	"regexp"
	"time"
)

const (
	cloudSQLBackupProjectFlag  = "project"
	cloudSQLBackupInstanceFlag = "instance"
	cloudSQLBackupStartFlag    = "backup-start-time"
	cloudSQLBackupStartLayout  = "15:04"
)

// CloudSQLBackupProbeName is the subcommand for the backup inventory probe.
const CloudSQLBackupProbeName = "cloudsql-backup-probe"

// CloudSQLBackupProbeUsage is the help line for the backup inventory command.
const CloudSQLBackupProbeUsage = "usage: envoy-infra " + CloudSQLBackupProbeName +
	" --" + cloudSQLBackupProjectFlag + " PROJECT --" + cloudSQLBackupInstanceFlag +
	" INSTANCE --" + cloudSQLBackupStartFlag + " HH:MM\n"

// BrokerBackupProbeMessage identifies the inventory result in structured logs.
const BrokerBackupProbeMessage = "broker Cloud SQL backup probe"

// BrokerBackupProbeResult is the outcome reported by the backup inventory probe.
type BrokerBackupProbeResult string

const (
	BrokerBackupProbeOK      BrokerBackupProbeResult = "ok"
	BrokerBackupProbeMissing BrokerBackupProbeResult = "missing"
	BrokerBackupProbeNotDue  BrokerBackupProbeResult = "not_due"
	BrokerBackupProbeUnknown BrokerBackupProbeResult = "unknown"
)

// BrokerBackupProbeResults returns the outcomes that the probe can report.
func BrokerBackupProbeResults() []BrokerBackupProbeResult {
	return []BrokerBackupProbeResult{BrokerBackupProbeOK, BrokerBackupProbeMissing, BrokerBackupProbeNotDue, BrokerBackupProbeUnknown}
}

var (
	cloudSQLBackupProject  = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	cloudSQLBackupInstance = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// CloudSQLBackupProbeArgs renders the backup probe subcommand and its options.
func CloudSQLBackupProbeArgs(project, instance, start string) []string {
	return []string{
		CloudSQLBackupProbeName, "--" + cloudSQLBackupProjectFlag, project,
		"--" + cloudSQLBackupInstanceFlag, instance, "--" + cloudSQLBackupStartFlag, start,
	}
}

// CloudSQLBackupProbeOptions names the Cloud SQL instance and UTC backup window start.
type CloudSQLBackupProbeOptions struct {
	Project, Instance string
	StartTime         time.Time
}

// ParseCloudSQLBackupProbeArgs validates the options that follow the subcommand.
func ParseCloudSQLBackupProbeArgs(args []string) (CloudSQLBackupProbeOptions, error) {
	flags := flag.NewFlagSet(CloudSQLBackupProbeName, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	project := flags.String(cloudSQLBackupProjectFlag, "", "Cloud SQL project ID")
	instance := flags.String(cloudSQLBackupInstanceFlag, "", "Cloud SQL instance name")
	start := flags.String(cloudSQLBackupStartFlag, "", "UTC backup window start")
	if err := flags.Parse(args); err != nil {
		return CloudSQLBackupProbeOptions{}, err
	}
	window, err := time.Parse(cloudSQLBackupStartLayout, *start)
	if flags.NArg() != 0 || !cloudSQLBackupProject.MatchString(*project) ||
		!cloudSQLBackupInstance.MatchString(*instance) || err != nil || window.Format(cloudSQLBackupStartLayout) != *start {
		return CloudSQLBackupProbeOptions{}, errors.New("invalid Cloud SQL backup probe options")
	}
	return CloudSQLBackupProbeOptions{Project: *project, Instance: *instance, StartTime: window}, nil
}
