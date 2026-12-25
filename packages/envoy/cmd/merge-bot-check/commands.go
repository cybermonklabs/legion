package main

type options struct {
	repo, fromFile, record, githubAPI, day, from, sha, base, head, fault string
	run, self                                                            int64
	cluster, project, namespace, principal                               string
	days, layers                                                         int
	attempt                                                              int
	members                                                              []causeMember
	staging                                                              bool
	refPrefix, since, until                                              string
	foreignJob, ownJob, ownJobToCancel                                   string
	live                                                                 bool
	githubTokenCommand                                                   string
	jobMinutesFile                                                       string
	mainRef                                                              string
	sourceManifest                                                       string
	profile                                                              string
	before                                                               string
	beforeTaken                                                          string
	rollbackStarted                                                      string
}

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
	ownJobsCommand(),
	buildTimeCommand(),
}
