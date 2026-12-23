//go:build e2e

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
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
