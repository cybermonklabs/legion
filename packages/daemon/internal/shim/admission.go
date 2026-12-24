package shim

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type turnAdmission struct {
	input      sync.Mutex
	closed     string
	held       [][]byte
	hostClosed bool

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
	if request.ReleasePresence && (!request.Closed || s.hostAdmission == "") {
		result.Error = "presence release requires a closed actor host"
		return result, nil
	}
	if request.Closed {
		a.closed = request.TransitionID
		if s.hostAdmission != "" {
			if !a.hostClosed {
				if status, err := hostAdmission(s.hostAdmission, "close"); err != nil {
					result.Error = err.Error()
					// A reply can be lost after the host has closed.
					a.hostClosed = !errors.Is(err, os.ErrNotExist)
					return result, nil
				} else {
					a.hostClosed = true
					result.Turn = status.Turn
				}
			}
			status, err := hostAdmission(s.hostAdmission, "status")
			if err != nil {
				result.Error = err.Error()
				return result, nil
			}
			result.Turn = result.Turn || status.Turn
			result.Background = status.Background != 0 || status.Timer != nil
			if request.ReleasePresence {
				if result.Turn {
					result.Error = "an actor host turn is still running"
					return result, nil
				}
				parked, err := hostAdmission(s.hostAdmission, "park")
				if err != nil {
					result.Error = err.Error()
					return result, nil
				}
				if parked.MailboxAttached == nil || *parked.MailboxAttached {
					result.Error = "the actor host did not confirm that its mailbox detached"
					return result, nil
				}
				result.PresenceReleased = true
			}
		}
	} else {
		if a.hostClosed {
			if _, err := hostAdmission(s.hostAdmission, "open"); err != nil {
				result.Error = err.Error()
				return result, nil
			}
			a.hostClosed = false
		}
		a.closed = ""
		for _, line := range a.held {
			frame, _ := shimwire.Decode(line) // Only decoded turn requests enter the queue.
			s.forwardDaemon(frame, line)
		}
		a.held = nil
	}
	s.order.Lock()
	defer s.order.Unlock()
	result.Turn = result.Turn || s.dedupe.TurnOrRequestRunning()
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

type actorHostStatus struct {
	Turn            bool     `json:"turn_running"`
	Background      int      `json:"background_jobs"`
	Timer           *float64 `json:"earliest_wakeup"`
	MailboxAttached *bool    `json:"mailbox_attached"`
}

func hostAdmission(path, command string) (actorHostStatus, error) {
	var status actorHostStatus
	deadline := time.Now().Add(3 * time.Second)
	conn, err := net.DialTimeout("unix", path, time.Until(deadline))
	if err != nil {
		return status, fmt.Errorf("dial host admission: %w", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(deadline); err != nil {
		return status, err
	}
	if _, err := io.WriteString(conn, command+"\n"); err != nil {
		return status, fmt.Errorf("send host admission %s: %w", command, err)
	}
	// Pointer fields distinguish a refusal/malformed response from a quiet host.
	var reply struct {
		Turn            *bool    `json:"turn_running"`
		Background      *int     `json:"background_jobs"`
		Timer           *float64 `json:"earliest_wakeup"`
		MailboxAttached *bool    `json:"mailbox_attached"`
	}
	if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&reply); err != nil {
		return status, fmt.Errorf("host admission %s did not answer: %w", command, err)
	}
	if reply.Turn == nil || reply.Background == nil || *reply.Background < 0 {
		return status, fmt.Errorf("host admission %s returned no valid work status", command)
	}
	return actorHostStatus{Turn: *reply.Turn, Background: *reply.Background, Timer: reply.Timer, MailboxAttached: reply.MailboxAttached}, nil
}
