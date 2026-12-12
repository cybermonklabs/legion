package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A failed sample has no figures: a missing counter or listener is not a measured zero.
type bootListenFigures struct {
	overflows, drops, somaxconn, acceptQueue uint64
	listenRow                                string
}

type bootNetRead struct {
	at   time.Time
	stat *bootListenFigures
	err  error
}

// bootReadNet uses the same sampler command and parser for setup and periodic observations.
// Its caller supplies the context and keeps the raw output, including output from failed execs.
func bootReadNet(ctx context.Context, sampler string) (bootNetRead, []byte) {
	const script = `status=0
for path in /proc/net/netstat /proc/net/snmp /proc/net/tcp /proc/net/tcp6; do
  printf '%s\n' "$path"
  cat "$path" || status=1
done
for path in /proc/sys/net/core/somaxconn /proc/sys/net/ipv4/tcp_max_syn_backlog /proc/sys/net/ipv4/tcp_syncookies /proc/sys/net/ipv4/tcp_abort_on_overflow; do
  printf '%s ' "$path"
  cat "$path" || status=1
done
exit "$status"
`
	read := bootNetRead{at: time.Now()}
	output, err := exec.CommandContext(ctx, "docker", "exec", sampler, "sh", "-c", script).CombinedOutput()
	if err != nil {
		read.err = fmt.Errorf("docker exec %s sh net sample: %w", sampler, err)
	} else {
		read.stat, read.err = bootNetStat(string(output))
	}
	return read, output
}

// bootNetStat reads the labelled proc files emitted by the sampler's shell script.
func bootNetStat(content string) (*bootListenFigures, error) {
	sections := map[string][]string{}
	section := ""
	var somaxconn *uint64
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "/proc/net/") {
			section = line
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == "/proc/sys/net/core/somaxconn" {
			if len(fields) != 2 || somaxconn != nil {
				return nil, errors.New("net sample has malformed or repeated somaxconn")
			}
			value, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("net sample's somaxconn is no count: %w", err)
			}
			somaxconn = &value
		}
		sections[section] = append(sections[section], line)
	}
	if somaxconn == nil {
		return nil, errors.New("net sample holds no somaxconn")
	}
	figures := &bootListenFigures{somaxconn: *somaxconn}
	foundCounters := false
	netstat := sections["/proc/net/netstat"]
	for i, line := range netstat {
		header := strings.Fields(line)
		if len(header) == 0 || header[0] != "TcpExt:" {
			continue
		}
		if i+1 >= len(netstat) {
			return nil, errors.New("net sample has malformed TcpExt counters")
		}
		values := strings.Fields(netstat[i+1])
		if len(values) != len(header) || values[0] != "TcpExt:" {
			return nil, errors.New("net sample's TcpExt names and values do not match")
		}
		found := map[string]bool{}
		for column, name := range header[1:] {
			if name != "ListenOverflows" && name != "ListenDrops" {
				continue
			}
			value, err := strconv.ParseUint(values[column+1], 10, 64)
			if err != nil || found[name] {
				return nil, fmt.Errorf("net sample's TcpExt %s is malformed or repeated", name)
			}
			found[name] = true
			if name == "ListenOverflows" {
				figures.overflows = value
			} else {
				figures.drops = value
			}
		}
		if !found["ListenOverflows"] || !found["ListenDrops"] {
			return nil, errors.New("net sample's TcpExt holds no ListenOverflows or ListenDrops")
		}
		foundCounters = true
		break
	}
	if !foundCounters {
		return nil, errors.New("net sample holds no TcpExt counters")
	}
	for _, line := range sections["/proc/net/tcp"] {
		fields := strings.Fields(line)
		if len(fields) < 4 || !strings.EqualFold(fields[3], "0A") {
			continue
		}
		local := strings.Split(fields[1], ":")
		if len(local) != 2 || !strings.EqualFold(local[1], "20FB") {
			continue
		}
		if len(fields) < 5 || figures.listenRow != "" {
			return nil, errors.New("net sample's TCP 8443 listener is malformed or repeated")
		}
		queues := strings.Split(fields[4], ":")
		if len(queues) != 2 {
			return nil, errors.New("net sample's TCP 8443 listener has no rx_queue")
		}
		queue, err := strconv.ParseUint(queues[1], 16, 64)
		if err != nil {
			return nil, fmt.Errorf("net sample's TCP 8443 rx_queue is no count: %w", err)
		}
		figures.acceptQueue, figures.listenRow = queue, line
	}
	if figures.listenRow == "" {
		return nil, errors.New("net sample holds no IPv4 LISTEN row for TCP 8443")
	}
	return figures, nil
}

type bootListenInterval struct {
	FromSecond            float64 `json:"from_second"`
	ToSecond              float64 `json:"to_second"`
	ListenOverflowsGrowth *uint64 `json:"listen_overflows_growth"`
	ListenDropsGrowth     *uint64 `json:"listen_drops_growth"`
}

type bootSidecarListen struct {
	Index                   int                  `json:"index"`
	Samples                 int                  `json:"samples"`
	FailedSamples           int                  `json:"failed_samples"`
	FirstSuccessfulSecond   *float64             `json:"first_successful_second"`
	LastSuccessfulSecond    *float64             `json:"last_successful_second"`
	ListenOverflowsGrowth   *uint64              `json:"listen_overflows_growth"`
	ListenDropsGrowth       *uint64              `json:"listen_drops_growth"`
	LargestAcceptQueue      *uint64              `json:"largest_accept_queue"`
	Somaxconn               *uint64              `json:"somaxconn"`
	EffectiveBacklogDerived *uint64              `json:"effective_backlog_derived"`
	Intervals               []bootListenInterval `json:"intervals"`
}

type bootListenData struct {
	Sidecars             []bootSidecarListen `json:"per_sidecar"`
	Errors               []string            `json:"read_errors"`
	EffectiveBacklogNote string              `json:"effective_backlog_note"`
}

func bootListenCounterGrowth(first, last uint64) *uint64 {
	if last < first {
		return nil
	}
	growth := last - first
	return &growth
}

// Every interval keeps its own missing data. A failed sample or a counter reset also voids
// whole-window growth, even if a later counter rose past the first successful sample's value.
func bootSidecarListenData(start time.Time, sidecars [][]bootNetRead) bootListenData {
	data := bootListenData{Sidecars: make([]bootSidecarListen, 0, len(sidecars)), Errors: []string{},
		EffectiveBacklogNote: "derived, not measured: min(nginx's default Linux backlog of 511, the last successful somaxconn)"}
	for i, reads := range sidecars {
		entry := bootSidecarListen{Index: i, Samples: len(reads), Intervals: []bootListenInterval{}}
		var first, last *bootNetRead
		overflowsFell, dropsFell := false, false
		for n := range reads {
			read := &reads[n]
			ok := read.err == nil && read.stat != nil
			if n > 0 {
				previous := &reads[n-1]
				interval := bootListenInterval{FromSecond: previous.at.Sub(start).Seconds(), ToSecond: read.at.Sub(start).Seconds()}
				if ok && previous.err == nil && previous.stat != nil {
					interval.ListenOverflowsGrowth = bootListenCounterGrowth(previous.stat.overflows, read.stat.overflows)
					interval.ListenDropsGrowth = bootListenCounterGrowth(previous.stat.drops, read.stat.drops)
				}
				entry.Intervals = append(entry.Intervals, interval)
			}
			if !ok {
				entry.FailedSamples++
				if len(data.Errors) < 5 {
					err := read.err
					if err == nil {
						err = errors.New("sample has no parsed figures")
					}
					data.Errors = append(data.Errors, fmt.Sprintf("sidecar %d at second %.3f: %v", i, read.at.Sub(start).Seconds(), err))
				}
				continue
			}
			if first == nil {
				first = read
			}
			if last != nil {
				overflowsFell = overflowsFell || read.stat.overflows < last.stat.overflows
				dropsFell = dropsFell || read.stat.drops < last.stat.drops
			}
			last = read
			if entry.LargestAcceptQueue == nil || read.stat.acceptQueue > *entry.LargestAcceptQueue {
				queue := read.stat.acceptQueue
				entry.LargestAcceptQueue = &queue
			}
		}
		if first != nil {
			firstSecond, lastSecond := first.at.Sub(start).Seconds(), last.at.Sub(start).Seconds()
			entry.FirstSuccessfulSecond, entry.LastSuccessfulSecond = &firstSecond, &lastSecond
			somaxconn, backlog := last.stat.somaxconn, min(uint64(511), last.stat.somaxconn)
			entry.Somaxconn, entry.EffectiveBacklogDerived = &somaxconn, &backlog
			if first != last && entry.FailedSamples == 0 {
				if !overflowsFell {
					entry.ListenOverflowsGrowth = bootListenCounterGrowth(first.stat.overflows, last.stat.overflows)
				}
				if !dropsFell {
					entry.ListenDropsGrowth = bootListenCounterGrowth(first.stat.drops, last.stat.drops)
				}
			}
		}
		data.Sidecars = append(data.Sidecars, entry)
	}
	return data
}

const bootNetStatFixture = `/proc/net/netstat
TcpExt: SyncookiesSent ListenDrops ListenOverflows Other
TcpExt: 0 19 7 123
/proc/net/snmp
Tcp: RtoAlgorithm
Tcp: 1
/proc/net/tcp
  sl  local_address rem_address   st tx_queue:rx_queue tr tm->when retrnsmt uid timeout inode
   0: 00000000:20FB 00000000:0000 0A 00000000:0000002A 00:00000000 00000000 0 0 1
   1: 00000000:20FB 00000000:0000 01 00000000:000000FF 00:00000000 00000000 0 0 2
   2: 00000000:1F90 00000000:0000 0A 00000000:000000FF 00:00000000 00000000 0 0 3
/proc/net/tcp6
  sl  local_address rem_address st tx_queue:rx_queue
/proc/sys/net/core/somaxconn 4096
/proc/sys/net/ipv4/tcp_max_syn_backlog 4096
/proc/sys/net/ipv4/tcp_syncookies 1
/proc/sys/net/ipv4/tcp_abort_on_overflow 0
`

func TestBootReadNetRetainsRawOutputAndFailureCause(t *testing.T) {
	// Not parallel: t.Setenv changes PATH and the sampler's output and status for the whole process.
	bin := t.TempDir()
	const docker = `#!/bin/sh
if [ "$#" -ne 5 ] || [ "$1" != exec ] || [ "$2" != fixture-sampler ] || [ "$3" != sh ] || [ "$4" != -c ] || [ -z "$5" ]; then
  printf 'unexpected sampler invocation\n' >&2
  exit 2
fi
printf '%s' "$LEGION_TEST_BOOT_NET_OUTPUT"
exit "$LEGION_TEST_BOOT_NET_STATUS"
`
	if err := execfile.Write(filepath.Join(bin, "docker"), []byte(docker), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, row := range []struct {
		name, output, wantError string
		status                  int
	}{
		{name: "successful observation", output: bootNetStatFixture},
		{name: "parse failure", output: "/proc/net/netstat\nunreadable", wantError: "no somaxconn"},
		{name: "exec failure", output: "cat: permission denied\n", wantError: "exit status 17", status: 17},
		{name: "exec failure with complete figures", output: bootNetStatFixture, wantError: "exit status 17", status: 17},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("LEGION_TEST_BOOT_NET_OUTPUT", row.output)
			t.Setenv("LEGION_TEST_BOOT_NET_STATUS", strconv.Itoa(row.status))
			read, output := bootReadNet(testwait.Context(t), "fixture-sampler")
			if string(output) != row.output || read.at.IsZero() {
				t.Fatalf("observation lost raw output or its time: %+v, %q", read, output)
			}
			if row.wantError == "" {
				if read.err != nil || read.stat == nil || read.stat.overflows != 7 || read.stat.drops != 19 ||
					read.stat.somaxconn != 4096 || read.stat.acceptQueue != 42 {
					t.Fatalf("successful observation was not parsed: %+v", read)
				}
				return
			}
			if read.stat != nil || read.err == nil || !strings.Contains(read.err.Error(), row.wantError) {
				t.Fatalf("failed observation has figures or lost its cause: %+v", read)
			}
			if row.status != 0 {
				var exit *exec.ExitError
				if !errors.As(read.err, &exit) || exit.ExitCode() != row.status {
					t.Fatalf("exec failure lost its exit cause: %v", read.err)
				}
			}
		})
	}
}

func TestBootNetStatParsesCountersAndIPv4ListenQueue(t *testing.T) {
	t.Parallel()
	figures, err := bootNetStat(bootNetStatFixture)
	if err != nil {
		t.Fatal(err)
	}
	if figures.overflows != 7 || figures.drops != 19 || figures.somaxconn != 4096 || figures.acceptQueue != 42 || !strings.Contains(figures.listenRow, "20FB") {
		t.Fatalf("wrong net sample: %+v", figures)
	}
	zero, err := bootNetStat(strings.NewReplacer("0 19 7 123", "0 0 0 123", "0000002A", "00000000").Replace(bootNetStatFixture))
	if err != nil || zero == nil || zero.overflows != 0 || zero.drops != 0 || zero.acceptQueue != 0 {
		t.Fatalf("measured zeros were not retained: %+v, %v", zero, err)
	}
}

func TestBootNetStatKeepsMalformedAndMissingFiguresUnknown(t *testing.T) {
	t.Parallel()
	const listenRow = "   0: 00000000:20FB 00000000:0000 0A 00000000:0000002A 00:00000000 00000000 0 0 1"
	for _, change := range []struct{ name, old, replacement string }{
		{"missing counters", "TcpExt:", "Other:"},
		{"missing overflow", "ListenOverflows", "OtherCount"},
		{"missing drops", "ListenDrops", "OtherCount"},
		{"short values", "0 19 7 123", "0 19 7"},
		{"bad counter", "0 19 7 123", "0 nope 7 123"},
		{"negative counter", "0 19 7 123", "0 19 -1 123"},
		{"missing somaxconn", "/proc/sys/net/core/somaxconn", "/proc/sys/net/core/other"},
		{"bad somaxconn", "somaxconn 4096", "somaxconn nope"},
		{"repeated somaxconn", "somaxconn 4096", "somaxconn 4096\n/proc/sys/net/core/somaxconn 4096"},
		{"missing listener", "20FB", "20FC"},
		{"repeated listener", listenRow, listenRow + "\n" + listenRow},
		{"only tcp6 listener", "/proc/net/tcp\n", "/proc/net/tcp6\n"},
		{"bad queue", "0000002A", "nothex"},
		{"missing queue", "00000000:0000002A", "0000002A"},
		{"not listening", " 0A ", " 01 "},
	} {
		t.Run(change.name, func(t *testing.T) {
			figures, err := bootNetStat(strings.ReplaceAll(bootNetStatFixture, change.old, change.replacement))
			if err == nil || figures != nil {
				t.Fatalf("bad sample has known figures: %+v, %v", figures, err)
			}
		})
	}
}

func TestBootSidecarListenDataPreservesGrowthAndMissingSamples(t *testing.T) {
	t.Parallel()
	start := time.Unix(100, 0)
	read := func(second int, overflows, drops, queue, somaxconn uint64) bootNetRead {
		return bootNetRead{at: start.Add(time.Duration(second) * time.Second),
			stat: &bootListenFigures{overflows: overflows, drops: drops, acceptQueue: queue, somaxconn: somaxconn}}
	}
	good := []bootNetRead{read(0, 2, 3, 4, 4096), read(60, 5, 8, 12, 4096), read(120, 10, 13, 1, 128)}
	entry := bootSidecarListenData(start, [][]bootNetRead{good}).Sidecars[0]
	if entry.Samples != 3 || entry.FailedSamples != 0 || *entry.FirstSuccessfulSecond != 0 || *entry.LastSuccessfulSecond != 120 ||
		*entry.ListenOverflowsGrowth != 8 || *entry.ListenDropsGrowth != 10 || *entry.LargestAcceptQueue != 12 ||
		*entry.Somaxconn != 128 || *entry.EffectiveBacklogDerived != 128 || len(entry.Intervals) != 2 ||
		*entry.Intervals[0].ListenOverflowsGrowth != 3 || *entry.Intervals[1].ListenDropsGrowth != 5 {
		t.Fatalf("wrong successful summary: %+v", entry)
	}
	failed := append([]bootNetRead(nil), good...)
	failed[1].err, failed[1].stat = errors.New("sampler failed"), nil
	data := bootSidecarListenData(start, [][]bootNetRead{failed})
	entry = data.Sidecars[0]
	if entry.FailedSamples != 1 || entry.ListenOverflowsGrowth != nil || entry.ListenDropsGrowth != nil || len(data.Errors) != 1 {
		t.Fatalf("failure was bridged by growth: %+v", entry)
	}
	for _, interval := range entry.Intervals {
		if interval.ListenOverflowsGrowth != nil || interval.ListenDropsGrowth != nil {
			t.Fatalf("growth crosses a failed sample: %+v", interval)
		}
	}
	for _, samples := range [][]bootNetRead{nil, {good[0]}, {{at: start, err: errors.New("failed")}}} {
		entry := bootSidecarListenData(start, [][]bootNetRead{samples}).Sidecars[0]
		if entry.ListenOverflowsGrowth != nil || entry.ListenDropsGrowth != nil {
			t.Fatalf("growth without two successful samples: %+v", entry)
		}
	}
	entry = bootSidecarListenData(start, [][]bootNetRead{{good[0]}}).Sidecars[0]
	if *entry.EffectiveBacklogDerived != 511 {
		t.Fatalf("nginx's default backlog was not clamped: %+v", entry)
	}
}

func TestBootSidecarListenDataVoidsCounterResetsAndBoundsErrors(t *testing.T) {
	t.Parallel()
	start := time.Unix(100, 0)
	reads := []bootNetRead{
		{at: start, stat: &bootListenFigures{overflows: 10, drops: 2}},
		{at: start.Add(time.Minute), stat: &bootListenFigures{overflows: 1, drops: 3}},
		{at: start.Add(2 * time.Minute), stat: &bootListenFigures{overflows: 20, drops: 5}},
	}
	entry := bootSidecarListenData(start, [][]bootNetRead{reads}).Sidecars[0]
	if entry.ListenOverflowsGrowth != nil || entry.Intervals[0].ListenOverflowsGrowth != nil ||
		*entry.Intervals[1].ListenOverflowsGrowth != 19 || *entry.ListenDropsGrowth != 3 {
		t.Fatalf("counter reset counted as growth: %+v", entry)
	}
	reads[1].stat.drops = 1
	entry = bootSidecarListenData(start, [][]bootNetRead{reads}).Sidecars[0]
	if entry.ListenDropsGrowth != nil || entry.Intervals[0].ListenDropsGrowth != nil {
		t.Fatalf("ListenDrops reset counted as growth: %+v", entry)
	}
	for range 6 {
		reads = append(reads, bootNetRead{at: start.Add(3 * time.Minute), err: errors.New("read failed")})
	}
	data := bootSidecarListenData(start, [][]bootNetRead{reads, reads})
	entry = data.Sidecars[0]
	if entry.FailedSamples != 6 || data.Sidecars[1].FailedSamples != 6 || len(data.Errors) != 5 {
		t.Fatalf("wrong bounded error report: %+v", entry)
	}
}
