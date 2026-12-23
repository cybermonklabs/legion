// Command refillrig is the Go half of scripts/e2e-refill.sh, the rig that proves on a real listener
// and a real NATS server that the listener keeps its copy of a bucket while it reads the bucket
// again, refuses its two list routes while it cannot stand behind that copy, and publishes no
// active-sessions sample while it refuses. The script builds the processes, unless --binaries
// gives them, and starts and signals them; this does what a shell cannot do fast or exactly:
//
//   - seed writes session and interest records straight into their buckets, and register writes
//     them through the listener's own registration route (POST /v1/interests/subscribe);
//   - recreate deletes a bucket and creates it again with the same stream config, then fills it,
//     and can write when each record of the fill was acknowledged, so a judge knows what the new
//     bucket held at any moment of a fill that a read overlapped;
//   - poll asks one list route, or /metrics, as fast as it answers until it is signalled, and writes
//     one line per answer saying which seeded records it held;
//   - await waits for a listener log line, and can signal a process the moment it appears (and
//     continue a stopped one a fixed time later);
//   - readhold relays the listener's NATS connections and, once the script arms it for a phase,
//     holds the read of the recreated bucket under way, from the record at half the read's first
//     pending count, until the script's release file comes or its limit passes, logging what it
//     held; release follows a poll's file and, at its first answer that began inside the read,
//     creates that release file, so the read waits for its observation and never for a set time;
//   - judge reads the polls beside the listener's own log lines, and the relay's log, and prints
//     the scenario's verdict: PASS, FAIL <reason>, or INVALID <reason> when the run missed the
//     window it was meant to observe, which is never a pass.
//
// Every record belongs to a named set: session id ses_refill_<set>_<index>, title
// "refill <set> <index> v<variant>" and directory /refill/<set>/v<variant>, in the session record
// and the interest row alike, so a poll tells which set a row is from and which version of it the
// listener answered: a session row by its title, an interest row by its directory, which the
// listener keeps from a registration. A set is written on the command line as
// name=count[:variant] (variant 1 by default), several separated by commas.
//
// Each file holds one of those roles: main.go dispatches the commands; records.go names a set's
// records and builds them; seed.go writes them straight into a bucket (seed, and recreate's fill),
// register.go through the listener's route (register), and recreate.go recreates a bucket and
// writes its fill log; poll.go polls a route and reads the polls back; await.go reads the
// listener's log and waits on it; readhold.go holds a read in the relay and release.go ends the
// hold. judge.go holds what every judge shares: the expectation a list is held to, the verdict and
// the log lines the judges look for. judge_reread.go, judge_interrupt.go, judge_boot_outage.go and
// judge_recreate_live.go hold one judge each, boot and outage together because they share their
// gauge checks.
//
// It is also the Go half of scripts/check-session-consumer-list.sh, which runs a real listener
// against natsd through a proxy that rewrites the stream's consumer list answers, and judges what
// the listener's session consumer sweep asked, deleted and recorded:
//
//   - listproxy relays the listener's NATS connection, passing every byte on unchanged but the
//     answers to the consumer list, which it reports missing, replaces with the server's stand-in
//     for a consumer whose peers are all offline, or refuses as a cluster with no meta leader does,
//     by a rules file it reads again at each request, logging every list request and both answers;
//   - stale creates session consumers straight on the server, as the listener creates one, for
//     sessions with no record; snapshot writes the stream's complete consumer list and the
//     sessions' resume records, read straight from the server; listrules checks a snapshot's
//     layout and writes a case's rules;
//   - listjudge prints the case's verdict from the snapshots, the proxy's log and the listener's
//     log lines.
//
// listproxy.go holds the proxy, consumerlist.go stale, snapshot and listrules, and
// judge_consumer_list.go listjudge.
//
// It is a test fixture, not a product, and lives under internal/testnats beside natsd, the server
// both scripts run.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	commands := map[string]func([]string) error{
		"seed":      runSeed,
		"register":  runRegister,
		"recreate":  runRecreate,
		"poll":      runPoll,
		"await":     runAwait,
		"readhold":  runReadhold,
		"release":   runRelease,
		"judge":     runJudge,
		"listproxy": runListProxy,
		"stale":     runStale,
		"snapshot":  runSnapshot,
		"listrules": runListRules,
		"listjudge": runListJudge,
	}
	run, ok := commands[os.Args[1]]
	if !ok {
		usage()
		os.Exit(2)
	}
	if err := run(os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "refillrig %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: refillrig seed|register|recreate|poll|await|readhold|release|judge|listproxy|stale|snapshot|listrules|listjudge [flags]; refillrig <command> -h lists a command's flags")
}
