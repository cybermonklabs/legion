package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	repository    = "acme/widgets"
	issue         = "ACME-4"
	defaultBranch = "main"
	role          = "reviewer"
	reviewHeadRef = "refs/remotes/legion/head-under-review"
	originMainRef = "refs/remotes/origin/" + defaultBranch
)

const (
	v26FetchDeadline = time.Minute
	launchDeadline   = 5 * time.Minute
	plantWait        = 2 * time.Minute
	joinWait         = 10 * time.Second
	holdWait         = time.Minute
	childWait        = 30 * time.Second
	settleWait       = 5 * time.Second
	versionWait      = 30 * time.Second
	sampleEvery      = 50 * time.Millisecond
	outputKept       = 3000
	statusFD         = 3
)

const (
	scenarioDir = "scenario"
	pristineDir = "pristine"
	runsDir     = "runs"
	outDir      = "out"
	stateFile   = "state.json"
)

func main() {
	if filepath.Base(os.Args[0]) == "git" {
		faultGit()
		return
	}
	if len(os.Args) < 2 {
		usage()
	}
	args := os.Args[2:]
	switch os.Args[1] {
	case "state":
		os.Exit(stateCommand(args))
	case "binary":
		os.Exit(binaryCommand(args))
	case "report":
		os.Exit(reportCommand(args))
	case "shim":
		shim()
	default:
		usage()
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage: reviewclonereplay state -work <dir>
       reviewclonereplay binary -work <dir> -name <name> -legion <path> -source <text> [-fixed]
       reviewclonereplay report -work <dir> -run <id> -harness <commit> -image <ref> -binary <name>...
       reviewclonereplay shim
`)
	os.Exit(2)
}

func logf(format string, args ...any) { fmt.Printf("reviewclonereplay: "+format+"\n", args...) }

func writeRecord(path string, record any) int {
	body, err := json.MarshalIndent(record, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o755)
	}
	if err == nil {
		err = os.WriteFile(path, append(body, '\n'), 0o644)
	}
	if err != nil {
		logf("write %s: %v", path, err)
		return 1
	}
	logf("wrote %s", path)
	return 0
}

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }
