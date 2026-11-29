package main

import (
	"slices"
	"strconv"
	"strings"
)

// ghRunWatchFloor is the fewest seconds between two polls of a `gh run watch` that `legion gh`
// runs. Each poll reads the run, its workflow, its jobs and the annotations of each job still in
// progress (pkg/cmd/run/watch of gh 2.98.0 and 2.104.0): at least 3 REST calls against the
// installation's limit, and at gh's default of 3 seconds up to 1,200 polls an hour. The daemon
// wakes a role when CI on its head settles, so a watch in a pane gains nothing from faster polls.
const ghRunWatchFloor = 60

// ghRunWatchNotice is the line runGh prints to standard error when ghRunWatchArgs raised the
// interval.
var ghRunWatchNotice = "legion gh: run watch polls every " + strconv.Itoa(ghRunWatchFloor) +
	" seconds; the daemon wakes the role when CI on its head settles"

// ghRunWatchArgs is args with `--interval 60` (ghRunWatchFloor) added where the interval gh
// would read from them is under the floor, and whether it added it. runGh calls it only for a
// call ghroute.TargetOf resolved to `run watch`, so it reads args as gh's pflag does: the last
// -i or --interval wins, in each of its forms (`-i N`, `-i=N`, `-iN`, `--interval N`,
// `--interval=N`), its value read as pflag reads an int, and with none the interval is gh's
// default, 3. The flag goes last, before a `--` that ends the options, so gh reads it as the last
// interval and every argument the caller gave stays as given. A value pflag would refuse is left
// for gh to refuse. No other option's value is read as an interval: the inherited -R/--repo is
// the one other option of `run watch` that takes a value, and TargetOf refuses one that is no
// OWNER/REPO. TestGhRunWatchHelpIsWhatGhRunWatchArgsReads holds gh's help to its options and its
// default of 3.
func ghRunWatchArgs(args []string) ([]string, bool) {
	interval := int64(3)
	end := len(args)
	for i := 0; i < end; i++ {
		arg := args[i]
		var value string
		switch {
		case arg == "--":
			end = i
			continue
		case arg == "--interval" || arg == "-i":
			i++
			if i == end {
				return args, false
			}
			value = args[i]
		case strings.HasPrefix(arg, "--interval="):
			value = strings.TrimPrefix(arg, "--interval=")
		case strings.HasPrefix(arg, "-i"):
			value = strings.TrimPrefix(strings.TrimPrefix(arg, "-i"), "=")
		default:
			continue
		}
		parsed, err := strconv.ParseInt(value, 0, 64)
		if err != nil {
			return args, false
		}
		interval = parsed
	}
	if interval >= ghRunWatchFloor {
		return args, false
	}
	return slices.Insert(args, end, "--interval", strconv.Itoa(ghRunWatchFloor)), true
}
