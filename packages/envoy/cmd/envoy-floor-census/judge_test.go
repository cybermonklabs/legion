package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
)

// The census reads the kinds of connection the callout holds to the floor, and no other.
func TestTheCensusReadsTheKindsTheCalloutHoldsToTheFloor(t *testing.T) {
	t.Parallel()
	want := []string{string(config.NATSListener), string(config.NATSWebhookListener), string(config.NATSEdgeListener)}
	if !slices.Equal(listenerKinds, want) {
		t.Fatalf("the census reads the listener kinds %q, and the callout holds %q to the floor", listenerKinds, want)
	}
}

type reading struct {
	Kind    string `json:"kind"`
	Callout bool   `json:"callout"`
	Below   bool   `json:"below"`
	Build   string `json:"build"`
}

func judgeReadings(t *testing.T, connections []connection) []reading {
	t.Helper()
	library, err := filepath.Abs(filepath.Join("..", "..", "scripts", "lib"))
	if err != nil {
		t.Fatal(err)
	}
	judge, err := os.ReadFile(filepath.Join(library, "listener-floor-census-judge.jq"))
	if err != nil {
		t.Fatalf("read the judge: %v", err)
	}
	definitions, _, found := strings.Cut(string(judge), "\n. as $in\n")
	if !found {
		t.Fatal("the judge's definitions no longer end at its `. as $in` line, so this test cannot read them")
	}
	filter := filepath.Join(t.TempDir(), "readings.jq")
	if err := os.WriteFile(filter, []byte(definitions+`
[.[] | {
  kind: (listener_kind // ""),
  callout: is_callout,
  below: (.name | listener_marker_problem != null),
  build: (if (.name | has_unreadable_chars) then "" else (.name | build_token // "") end)
}]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(connections)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command("jq", "-c", "-L", library, "-f", filter)
	command.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("run the judge's definitions: %v\n%s", err, stderr.String())
	}
	var readings []reading
	if err := json.Unmarshal(out, &readings); err != nil {
		t.Fatalf("decode the judge's readings: %v\n%s", err, out)
	}
	return readings
}

// The census and the deploy gate's judge read each connection the same way: its kind, whether it is
// the callout's, whether it is below the floor, and its build.
func TestTheCensusReadsAConnectionAsTheDeployGatesJudgeDoes(t *testing.T) {
	t.Parallel()
	var connections []connection
	for _, user := range []string{"listener/example", "webhook-listener/example", "edge-listener/example", "listener", "listeners/example", "dispatch/example", brokerUser} {
		for _, name := range []string{
			"",
			"envoy-listener pod-1",
			"envoy-listener pod-1 " + buildA,
			"envoy-listener pod-1 listener-protocol@1",
			"envoy-listener pod-1 listener-protocol@1 " + buildA,
			"envoy-listener pod-1 listener-protocol@1 " + buildA + " privacy-required",
			"envoy-listener pod-1 listener-protocol@12 " + buildA,
			"envoy-listener pod-1 listener-protocol@0 " + buildA,
			"envoy-listener pod-1 listener-protocol@01 " + buildA,
			"envoy-listener pod-1 listener-protocol@ " + buildA,
			"envoy-listener pod-1 listener-protocol@-1 " + buildA,
			"envoy-listener pod-1 listener-protocol@9223372036854775807 " + buildA,
			"envoy-listener pod-1 listener-protocol@9223372036854775808 " + buildA,
			"envoy-listener pod-1 listener-protocol@1 listener-protocol@1 " + buildA,
			"envoy-listener pod-1 listener-protocol@1 " + buildA + "\n",
			"envoy-listener\tpod-1 listener-protocol@1 " + buildA,
			"envoy-listener \ufffd listener-protocol@1 " + buildA,
			"envoy-listener pod-1 listener-protocol@1 legion@ABCDEF",
			"envoy-listener pod-1 listener-protocol@1 " + strings.ToUpper(buildA),
			buildA + " envoy-listener pod-1",
			"omp-ses_1 @sjawhar/pi-envoy@21.0.0",
			"omp-ses_1 @sjawhar/other@21.0.0",
			"envoy-broker-callout",
			"envoy-broker-callout " + buildA,
			"envoy-broker-callout  privacy-required",
			"envoy-broker-callout\t" + buildA,
			"envoy-broker-callouts " + buildA,
			"a envoy-broker-callout " + buildA,
		} {
			connections = append(connections, connection{CID: uint64(len(connections) + 1), User: user, Name: name})
		}
	}
	judged := judgeReadings(t, connections)
	if len(judged) != len(connections) {
		t.Fatalf("the judge read %d of %d connections", len(judged), len(connections))
	}
	for i, conn := range connections {
		kind := listenerKind(conn.User)
		got := reading{Kind: kind, Callout: kind == "" && isCallout(conn.Name), Below: !bus.AtListenerProtocolFloor(conn.Name), Build: bus.NamedBuild(conn.Name)}
		if got != judged[i] {
			t.Errorf("the connection %q of user %q reads %+v here and %+v in the judge", conn.Name, conn.User, got, judged[i])
		}
	}
}
