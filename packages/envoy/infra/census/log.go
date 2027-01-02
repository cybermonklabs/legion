package census

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/strictjson"
)

type machineRecord struct {
	SchemaVersion int             `json:"schemaVersion"`
	StartedAt     string          `json:"startedAt"`
	FinishedAt    string          `json:"finishedAt"`
	Servers       []ServerReading `json:"servers"`
	Unknown       []string        `json:"unknown"`
}

var errHubUnnamed = errors.New("census pod log names no one hub: it needs exactly one line reading start=<time> hub=<namespace>/<statefulset>")

func parseLog(log string) (Reading, map[string]Health, error) {
	fail := func() (Reading, map[string]Health, error) {
		return Reading{}, nil, errors.New("census log has incomplete or invalid machine evidence")
	}
	if len(log) > maxExpandedBytes {
		return fail()
	}
	lines := strings.Split(strings.TrimSuffix(log, "\n"), "\n")
	if len(lines) < 5 || lines[0] != "census-gzip-base64 begin" {
		return fail()
	}
	end := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "census-gzip-base64 end lines=") {
			if end >= 0 {
				return fail()
			}
			end = i
		}
	}
	if end < 2 || len(lines) != end+3 {
		return fail()
	}
	count, err := strconv.Atoi(strings.TrimPrefix(lines[end], "census-gzip-base64 end lines="))
	if err != nil || count != end-1 {
		return fail()
	}
	for i, prefix := range []string{"verdict session-user ", "verdict static-users "} {
		verdict := strings.TrimPrefix(lines[end+1+i], prefix)
		if verdict == lines[end+1+i] || (verdict != "PASS" && verdict != "FAIL") {
			return fail()
		}
	}
	body, err := expand(strings.Join(lines[1:end], ""))
	if err != nil {
		return fail()
	}
	var machine, files []byte
	var hubs []Hub
	for _, line := range strings.Split(string(body), "\n") {
		if start, found := strings.CutPrefix(line, "reading start="); found {
			_, name, _ := strings.Cut(start, " hub=")
			namespace, statefulSet, _ := strings.Cut(name, "/")
			hubs = append(hubs, Hub{Namespace: namespace, StatefulSet: statefulSet})
		}
		if strings.HasPrefix(line, "census-json-v1 ") {
			if machine != nil {
				return fail()
			}
			machine = []byte(strings.TrimPrefix(line, "census-json-v1 "))
		}
		if strings.HasPrefix(line, filesPrefix) {
			if files != nil {
				return fail()
			}
			files = []byte(strings.TrimPrefix(line, filesPrefix))
		}
	}
	if machine == nil {
		return fail()
	}
	if len(hubs) != 1 || hubs[0].Namespace == "" || hubs[0].StatefulSet == "" {
		return Reading{}, nil, errHubUnnamed
	}
	var record machineRecord
	if err := strictjson.Decode(machine, &record, []string{"schemaVersion", "startedAt", "finishedAt", "servers", "unknown"}); err != nil {
		return fail()
	}
	var object map[string]json.RawMessage
	_ = json.Unmarshal(machine, &object)
	if err := validateServers(object["servers"], false); err != nil || record.SchemaVersion != 1 || record.Unknown == nil {
		return fail()
	}
	health := make(map[string]Health, len(record.Servers))
	for _, server := range record.Servers {
		health[server.Name] = server.Healthz
	}
	reading := Reading{Hub: hubs[0], StartedAt: record.StartedAt, FinishedAt: record.FinishedAt, Servers: record.Servers}
	if len(record.Unknown) > 0 {
		return Reading{}, health, errors.New("census machine record reports unknown observations")
	}
	if files != nil {
		if err := readFiles(files, reading.Servers); err != nil {
			return fail()
		}
	}
	return reading, health, nil
}
