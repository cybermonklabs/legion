package shim

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type turnAdmission struct {
	input  sync.Mutex
	closed string
	held   [][]byte

	// s.order joins the shim's input and the harness's output.
	idle    map[int]uint64
	idleErr error
	capture sync.Once
}

func (s *shim) captureIdleProcesses() {
	table, err := memoryguard.Scan("/proc")
	var idle map[int]uint64
	if err == nil {
		shim, shimOK := table.Get(os.Getpid())
		harness, harnessOK := table.Get(s.child.Process.Pid)
		if !shimOK || !harnessOK {
			err = errors.New("the role's shim or harness is no longer visible")
		} else {
			idle = map[int]uint64{shim.PID: shim.StartTime}
			if init, ok := table.Get(shim.PPID); ok && init.PID == 1 {
				idle[init.PID] = init.StartTime
			}
			table.VisitHarnessProcesses(harness, func(p *memoryguard.Process) {
				idle[p.PID] = p.StartTime
			})
		}
	}
	s.order.Lock()
	s.admission.idle, s.admission.idleErr = idle, err
	s.order.Unlock()
}

func (s *shim) serveAdmission(conn net.Conn) {
	reader, writer := shimwire.NewReader(conn), json.NewEncoder(conn)
	for {
		line, err := reader.ReadLine()
		if err != nil {
			return
		}
		var request shimwire.WorkerAdmission
		if err := json.Unmarshal(line, &request); err != nil || request.Sequence == 0 {
			return
		}
		result, idle := s.setAdmission(request.Request)
		if err := writer.Encode(shimwire.WorkerAdmissionResult{Sequence: request.Sequence, Result: result, IdleProcs: idle}); err != nil {
			return
		}
	}
}

func (s *shim) setAdmission(request shimwire.LauncherAdmission) (shimwire.LauncherAdmissionResult, map[int]uint64) {
	a := &s.admission
	a.input.Lock()
	defer a.input.Unlock()
	result := shimwire.LauncherAdmissionResult{TransitionID: request.TransitionID, Closed: request.Closed}
	if request.TransitionID == "" || (a.closed != "" && a.closed != request.TransitionID) {
		result.Error = "admission transition does not match"
		return result, nil
	}
	if request.Closed {
		a.closed = request.TransitionID
	} else {
		a.closed = ""
		for _, line := range a.held {
			frame, _ := shimwire.Decode(line) // Only decoded turn requests enter the queue.
			s.forwardDaemon(frame, line)
		}
		a.held = nil
	}
	s.order.Lock()
	defer s.order.Unlock()
	result.Turn = s.dedupe.TurnOrRequestRunning()
	if !request.Closed {
		return result, nil
	}
	if a.idleErr != nil {
		result.Error = "read role processes at start: " + a.idleErr.Error()
	} else if a.idle == nil {
		result.Turn = true // The harness has not produced its first frame.
	}
	return result, a.idle
}
