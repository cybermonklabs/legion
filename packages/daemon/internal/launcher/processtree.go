package launcher

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

const (
	treeProcesses = 100
	commandRunes  = 512
	execReads     = 5
	clockTick     = time.Second / 100
	toolCallEntry = "PI_TOOL_CALL_ID="
)

func (p *agentProcess) Tree() (journal.ProcessTree, error) {
	return processTree("/proc", p.active.pid)
}

func processTree(root string, agent int) (journal.ProcessTree, error) {
	boot, err := bootTime(root)
	if err != nil {
		return journal.ProcessTree{}, err
	}
	pids, err := procPIDs(root)
	if err != nil {
		return journal.ProcessTree{}, fmt.Errorf("list the processes: %w", err)
	}
	slices.Sort(pids)
	var found []journal.Process
	children := map[int][]journal.Process{}
	for _, pid := range pids {
		switch process, ok := readProcess(root, pid, boot); {
		case !ok:
		case pid == agent:
			found = append(found, process)
		default:
			children[process.Parent] = append(children[process.Parent], process)
		}
	}
	if len(found) == 0 {
		return journal.ProcessTree{}, fmt.Errorf("the agent's own process %d could not be read", agent)
	}
	for at := 0; at < len(found); at++ {
		found = append(found, children[found[at].PID]...)
	}
	shown := found[:min(len(found), treeProcesses)]
	for i := range shown {
		command, call := commandOf(filepath.Join(root, strconv.Itoa(shown[i].PID)))
		shown[i].Command, shown[i].Call = cmp.Or(command, shown[i].Command), call
	}
	return journal.ProcessTree{Processes: shown, More: len(found) - len(shown)}, nil
}

func bootTime(root string) (time.Time, error) {
	stat, err := os.ReadFile(filepath.Join(root, "stat"))
	if err != nil {
		return time.Time{}, fmt.Errorf("read the boot time: %w", err)
	}
	for line := range strings.Lines(string(stat)) {
		if text, found := strings.CutPrefix(line, "btime "); found {
			seconds, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
			if err != nil {
				return time.Time{}, fmt.Errorf("read the boot time: %w", err)
			}
			return time.Unix(seconds, 0).UTC(), nil
		}
	}
	return time.Time{}, errors.New("the kernel gives no btime, so no start of a process is known")
}

func readProcess(root string, pid int, boot time.Time) (process journal.Process, ok bool) {
	stat, err := os.ReadFile(filepath.Join(root, strconv.Itoa(pid), "stat"))
	if err != nil {
		return journal.Process{}, false
	}
	first, last := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
	if first < 0 || last < first {
		return journal.Process{}, false
	}
	fields := strings.Fields(string(stat[last+1:]))
	if len(fields) < 20 {
		return journal.Process{}, false
	}
	var numbers [4]int64
	for i, at := range []int{1, 11, 12, 19} {
		if numbers[i], err = strconv.ParseInt(fields[at], 10, 64); err != nil {
			return journal.Process{}, false
		}
	}
	return journal.Process{
		PID: pid, Parent: int(numbers[0]), Command: "[" + string(stat[first+1:last]) + "]", State: fields[0],
		CPU: time.Duration(numbers[1]+numbers[2]) * clockTick, Since: boot.Add(time.Duration(numbers[3]) * clockTick),
	}, true
}

func commandOf(directory string) (command, call string) {
	for range execReads {
		before, _ := os.ReadFile(filepath.Join(directory, "cmdline"))
		environment, _ := os.ReadFile(filepath.Join(directory, "environ"))
		after, _ := os.ReadFile(filepath.Join(directory, "cmdline"))
		command, call = shownText(string(before)), ""
		for entry := range strings.SplitSeq(string(environment), "\x00") {
			if named, found := strings.CutPrefix(entry, toolCallEntry); found {
				call = shownText(named)
			}
		}
		if bytes.Equal(before, after) {
			break
		}
	}
	return command, call
}

func shownText(text string) string {
	return redact.Runes(strings.Join(strings.Fields(strings.ReplaceAll(text, "\x00", " ")), " "), commandRunes)
}
