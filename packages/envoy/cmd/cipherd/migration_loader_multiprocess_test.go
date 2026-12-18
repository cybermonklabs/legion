//go:build multiprocess

package main

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// servingSwitchMessage is the line a serving boot writes once the parsing Load has returned for a
// pending file of the closed numbered set, naming that file (store's servingPending), and
// setParsedMessage the line every parsing pgmigrate.Load writes once it has returned a set, naming
// its directory and each non-transactional file it parsed. LoadBuilt writes neither, so a boot
// whose set read is Load in place of LoadBuilt still leaves the second.
const (
	servingSwitchMessage = "broker: the serving boot parsed the migration set, since a file of the closed numbered set is pending"
	setParsedMessage     = "pgmigrate: parsed each non-transactional migration of the set"
)

type loadParse struct {
	Dir   string   `json:"dir"`
	Files []string `json:"non_transactional"`
}

// bootLoader is what a serving boot's log up to its listening line says of the loader its
// migration ran. The broker migrates before it listens, so that part of the log holds every line
// its migration wrote; a log with no listening line was not read to the migration's end, so it
// decides nothing (Read false).
type bootLoader struct {
	Read     bool        `json:"log_read_through_listening"`
	Parses   []loadParse `json:"parsing_loads"`
	Switches []string    `json:"switched_for"`
}

func readBootLoader(log string) bootLoader {
	_, boot, ok := listeningIn(log)
	if !ok {
		return bootLoader{}
	}
	l := bootLoader{Read: true}
	for _, record := range recordsWith(boot, setParsedMessage, nil) {
		var parse loadParse
		parse.Dir, _ = record["dir"].(string)
		files, _ := record["non_transactional"].([]any)
		for _, file := range files {
			name, _ := file.(string)
			parse.Files = append(parse.Files, name)
		}
		l.Parses = append(l.Parses, parse)
	}
	for _, record := range recordsWith(boot, servingSwitchMessage, nil) {
		file, _ := record["migration"].(string)
		l.Switches = append(l.Switches, file)
	}
	return l
}

// switchedCauses judges the loader clause's first half, closed-set-boot-lock's: a boot that finds a
// file of the closed numbered set pending switches from LoadBuilt to the parsing Load for it, so its
// log holds Load's line and a switch line naming that file. absent holds an unread log (withAbsent).
func (l bootLoader) switchedCauses(indexes []closedIndex) (failed, absent []string) {
	if !l.Read {
		return nil, []string{"the pending-file boot's log holds no listening line, so which loader it ran is unread"}
	}
	if len(l.Parses) == 0 {
		failed = append(failed, "the pending-file boot's log holds no parsing Load's line")
	}
	if !slices.ContainsFunc(l.Switches, func(file string) bool {
		return slices.ContainsFunc(indexes, func(index closedIndex) bool { return index.Name == file })
	}) {
		failed = append(failed, "the pending-file boot's log holds no switch to the parsing Load for a pending 0061/0062")
	}
	return failed, nil
}

// keptCauses judges boot, which must keep LoadBuilt: its log holds neither line.
func (l bootLoader) keptCauses(boot string) (failed, absent []string) {
	switch {
	case !l.Read:
		absent = append(absent, boot+"'s log holds no listening line, so which loader it ran is unread")
	case len(l.Parses) > 0 || len(l.Switches) > 0:
		failed = append(failed, boot+" ran the parsing Load")
	}
	return failed, absent
}

// recordedLoaderCauses judges the loader clause's second half, closed-set-boot-release's: the boot
// on the fully recorded database keeps LoadBuilt. A log without either line shows LoadBuilt only
// beside the same run's pending-file boot that logged both, which shows this binary writes them.
func recordedLoaderCauses(pending, recorded bootLoader, indexes []closedIndex) (failed, absent []string) {
	failed, absent = recorded.keptCauses("the boot on the fully recorded database")
	if len(failed) > 0 || len(absent) > 0 {
		return failed, absent
	}
	if witnessFailed, witnessAbsent := pending.switchedCauses(indexes); len(witnessFailed) > 0 || len(witnessAbsent) > 0 {
		absent = append(absent, "the same run's pending-file boot did not log both loader lines, so the fully recorded boot's silence does not show LoadBuilt")
	}
	return failed, absent
}

func TestEachServingBootsLogDecidesWhichLoaderItRan(t *testing.T) {
	t.Parallel()
	indexes := []closedIndex{
		{Migration: pgmigrate.Migration{Version: 61, Name: "0061_person_signin_tokens.up.sql"}, index: "oauth_access_tokens_signin"},
		{Migration: pgmigrate.Migration{Version: 62, Name: "0062_person_signin_credentials.up.sql"}, index: "launcher_credentials_thumbprint"},
	}
	const probe = "20261201000000_maintenance_probe_index.up.sql"
	line := func(record map[string]any) string {
		text, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		return string(text) + "\n"
	}
	listening := line(map[string]any{"severity": "INFO", "message": "broker listening", "addr": "127.0.0.1:41337"})
	parsed := line(map[string]any{"severity": "INFO", "message": setParsedMessage, "dir": "migrations", "non_transactional": []string{indexes[0].Name, indexes[1].Name, probe}})
	switched := func(file string) string {
		return line(map[string]any{"severity": "INFO", "message": servingSwitchMessage, "migration": file})
	}
	both := parsed + switched(indexes[0].Name)
	witness := both + listening
	for _, c := range []struct {
		name, property, log, pending string
		want                         auditStatus
	}{
		{"both lines", "closed-set-boot-lock", witness, "", auditPass},
		{"both lines, the switch for 0062", "closed-set-boot-lock", parsed + switched(indexes[1].Name) + listening, "", auditPass},
		{"neither line", "closed-set-boot-lock", listening, "", auditFail},
		{"Load's line without the switch", "closed-set-boot-lock", parsed + listening, "", auditFail},
		{"the switch without Load's line", "closed-set-boot-lock", switched(indexes[0].Name) + listening, "", auditFail},
		{"a switch for a file outside the closed set", "closed-set-boot-lock", parsed + switched(probe) + listening, "", auditFail},
		{"both lines only after listening", "closed-set-boot-lock", listening + both, "", auditFail},
		{"an empty log", "closed-set-boot-lock", "", "", auditUnknown},
		{"both lines and no listening line", "closed-set-boot-lock", both, "", auditUnknown},

		{"neither line beside the pending boot's two", "closed-set-boot-release", listening, witness, auditPass},
		{"Load's line", "closed-set-boot-release", parsed + listening, witness, auditFail},
		{"the switch line", "closed-set-boot-release", switched(indexes[0].Name) + listening, witness, auditFail},
		{"Load's line beside a pending boot without either", "closed-set-boot-release", parsed + listening, listening, auditFail},
		{"neither line beside a pending boot without the switch", "closed-set-boot-release", listening, parsed + listening, auditUnknown},
		{"neither line beside a pending boot without Load's line", "closed-set-boot-release", listening, switched(indexes[0].Name) + listening, auditUnknown},
		{"neither line beside an empty pending-boot log", "closed-set-boot-release", listening, "", auditUnknown},
		{"an empty log", "closed-set-boot-release", "", witness, auditUnknown},
		{"Load's line and no listening line", "closed-set-boot-release", parsed, witness, auditUnknown},

		{"neither line", "serving-boot-skips-concurrent", listening, "", auditPass},
		{"Load's line", "serving-boot-skips-concurrent", parsed + listening, "", auditFail},
		{"the switch line", "serving-boot-skips-concurrent", switched(indexes[0].Name) + listening, "", auditFail},
		{"an empty log", "serving-boot-skips-concurrent", "", "", auditUnknown},
	} {
		t.Run(c.property+": "+c.name, func(t *testing.T) {
			var failed, absent []string
			switch c.property {
			case "closed-set-boot-lock":
				failed, absent = readBootLoader(c.log).switchedCauses(indexes)
			case "closed-set-boot-release":
				failed, absent = recordedLoaderCauses(readBootLoader(c.pending), readBootLoader(c.log), indexes)
			default:
				failed, absent = servingBoot{Listened: true, SourceRecords: 1, Loader: readBootLoader(c.log)}.causes()
			}
			if got := raceVerdict(failed, withAbsent(failed, nil, absent)); got != c.want {
				t.Errorf("%s = %s, want %s; failed %q absent %q", c.property, got, c.want, failed, absent)
			}
		})
	}
}
