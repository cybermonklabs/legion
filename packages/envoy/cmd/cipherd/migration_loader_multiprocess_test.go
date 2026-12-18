//go:build multiprocess

package main

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// servingSwitchMessage is the line an earlier release's serving boot writes once the parsing Load
// has returned for a pending file of the closed numbered set, naming that file, and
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
	for _, c := range []struct {
		name, log string
		want      auditStatus
	}{
		{"neither line", listening, auditPass},
		{"Load's line", parsed + listening, auditFail},
		{"the switch line", switched(indexes[0].Name) + listening, auditFail},
		{"an empty log", "", auditUnknown},
	} {
		t.Run("serving-boot-skips-concurrent: "+c.name, func(t *testing.T) {
			failed, absent := servingBoot{Listened: true, SourceRecords: 1, Loader: readBootLoader(c.log)}.causes()
			if got := raceVerdict(failed, withAbsent(failed, nil, absent)); got != c.want {
				t.Errorf("serving-boot-skips-concurrent = %s, want %s; failed %q absent %q", got, c.want, failed, absent)
			}
		})
	}
}
