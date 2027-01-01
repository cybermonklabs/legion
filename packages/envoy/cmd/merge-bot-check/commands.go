package main

const (
	cutoverRulesetID int64 = 12331919
	legionAppID      int64 = 5341240
	ciWorkflowPath         = ".github/workflows/ci.yaml"
)

type options struct {
	repo, fromFile, record, githubAPI, day, from, sha, base, head, fault string
	run, self                                                            int64
	days, layers                                                         int
	attempt                                                              int
	members                                                              []causeMember
	staging                                                              bool
	refPrefix, since, until                                              string
	sharedCache                                                          string
	githubTokenCommand                                                   string
	googleTokenCommand, loggingAPI, monitoringAPI, logProject            string
	logCluster, logNamespace, logContainer, logApp                       string
	jobMinutesFile                                                       string
	mainRef                                                              string
	sourceManifest                                                       string
	profile                                                              string
	before                                                               string
	beforeTaken                                                          string
	rollbackStarted                                                      string
	requiredSet                                                          requiredSetTarget
}

var subcommands = []subcommand{
	requiredSetCommand(),
	stagingCommand(),
	causeCommand(),
	githubStackCommand(),
	writerCommand(),
	failingFirst(goalCommand()),
	untouchedCommand(),
	verdictTimeCommand(),
	rehearsalCommand(),
}
