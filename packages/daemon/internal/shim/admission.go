package shim

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"strconv"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type turnAdmission struct {
	input  sync.Mutex
	closed string
	held   [][]byte

	// s.order joins the shim's input and the harness's output.
	pending map[string]struct{}
	turn    bool
	idle    map[int]uint64
	idleErr error
	capture sync.Once
}

func (a *turnAdmission) observe(frame shimwire.Frame) {
	switch f := frame.(type) {
	case shimwire.AgentStart:
		a.turn = true
	case shimwire.AgentEnd:
		a.turn = false
	case shimwire.PromptResult:
		delete(a.pending, f.ID)
	case shimwire.Response:
		if f.Command == shimwire.TypePrompt {
			var data struct {
				AgentInvoked *bool `json:"agentInvoked"`
			}
			if !f.Success || (json.Unmarshal(f.Data, &data) == nil && data.AgentInvoked != nil && !*data.AgentInvoked) {
				delete(a.pending, f.ID)
			}
		}
	}
}

func (s *shim) captureIdleProcesses() {
	entries, err := os.ReadDir("/proc")
	var idle map[int]uint64
	if err == nil {
		idle = make(map[int]uint64)
		for _, entry := range entries {
			pid, parse := strconv.Atoi(entry.Name())
			if parse != nil {
				continue
			}
			stat, read := shimwire.ReadProcessStat(pid)
			if errors.Is(read, os.ErrNotExist) || errors.Is(read, os.ErrPermission) {
				continue
			}
			if read != nil {
				err = read
				break
			}
			idle[pid] = stat.Start
		}
	}
	s.order.Lock()
	s.admission.idle, s.admission.idleErr = idle, err
	s.order.Unlock()
}

func (s *shim) serveAdmission(conn net.Conn) {
	reader, writer := shimwire.NewReader(conn), shimwire.NewWriter(conn)
	for {
		line, err := reader.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		request, ok := frame.(shimwire.LauncherAdmission)
		if err != nil || !ok {
			return
		}
		if err := writer.WriteFrame(s.setAdmission(request)); err != nil {
			return
		}
	}
}

func (s *shim) setAdmission(request shimwire.LauncherAdmission) shimwire.LauncherAdmissionResult {
	a := &s.admission
	a.input.Lock()
	defer a.input.Unlock()
	result := shimwire.LauncherAdmissionResult{TransitionID: request.TransitionID, Sequence: request.Sequence}
	if request.TransitionID == "" || (a.closed != "" && a.closed != request.TransitionID) {
		result.Error = "admission transition does not match"
		return result
	}
	if request.Closed {
		a.closed = request.TransitionID
	} else {
		a.closed = ""
		for _, line := range a.held {
			frame, _ := shimwire.Decode(line) // Only decoded prompts enter the queue.
			s.forwardDaemon(frame, line)
		}
		a.held = nil
	}
	s.order.Lock()
	defer s.order.Unlock()
	result.Closed = request.Closed
	result.Turn = a.turn || len(a.pending) != 0
	if a.idleErr != nil {
		result.Error = "read role processes at start: " + a.idleErr.Error()
	} else if a.idle == nil {
		result.Turn = true // The harness has not produced its first frame.
	}
	result.IdleProcs = a.idle
	return result
}
