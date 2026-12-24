package claudebridge

import "slices"

type stepState struct {
	input                      nativeStep
	foreignTurn                bool
	command                    string
	commandInit, commandResult bool
	gen                        uint64
}

func (s *stepState) stepping() bool { return s.input.uuid != "" }

func (s *stepState) begin(input string, models uint64) {
	s.input = nativeStep{uuid: input, models: models}
	s.gen++
}

func (s *stepState) clear() {
	s.input = nativeStep{}
	s.foreignTurn = false
	s.gen++
}

func (s *stepState) namesInput(user string, users []string) bool {
	return s.input.uuid != "" && (user == s.input.uuid || slices.Contains(users, s.input.uuid))
}

func (s *stepState) anotherTurns(user string, users []string, version string) bool {
	if !s.stepping() || s.namesInput(user, users) || s.input.ended {
		return false
	}
	if user != "" || len(users) > 0 {
		return true
	}
	writes, known := writesLifecycle(version)
	return !s.input.started && (writes || !known)
}

type stepRow int

const (
	rowNone stepRow = iota
	rowInputStarted
	rowInputEnded
	rowCommand
)

func (s *stepState) lifecycle(command, state string, offered bool) stepRow {
	if command != "" && command == s.input.uuid {
		switch state {
		case "started":
			s.input.started = true
			return rowInputStarted
		case "completed", "cancelled", "discarded", "refused":
			return rowInputEnded
		}
		return rowNone
	}
	if state == "started" && offered {
		return rowNone
	}
	switch {
	case state == "started":
		s.command, s.commandInit, s.commandResult = command, true, true
	case command == s.command && command != "":
		s.command, s.commandInit, s.commandResult = "", false, false
	default:
		return rowNone
	}
	return rowCommand
}

func (s *stepState) inputEnds() (resultLine, bool) {
	s.input.ended = true
	s.gen++
	return s.inputEnd()
}

func (s *stepState) inputEnd() (resultLine, bool) {
	if !s.input.hasDeferred || s.input.taken {
		return resultLine{}, false
	}
	return s.input.deferred, true
}

type unrunStepEnd int

const (
	unrunOpen unrunStepEnd = iota
	unrunAtResult
	unrunNow
)

func (s *stepState) unrunEnd() unrunStepEnd {
	switch {
	case !s.stepping() || s.input.initialized:
		return unrunOpen
	case s.foreignTurn || s.input.hasDeferred:
		return unrunAtResult
	}
	return unrunNow
}

type stepInit int

const (
	initOutside stepInit = iota
	initOfCommand
	initOfStep
	initOfAnother
)

func (s *stepState) init(users []string) stepInit {
	switch {
	case s.commandInit && !slices.Contains(users, s.input.uuid):
		s.commandInit = false
		return initOfCommand
	case s.stepping() && (slices.Contains(users, s.input.uuid) || s.input.started && len(users) == 0):
		s.input.initialized, s.input.started = true, true
		return initOfStep
	case s.stepping():
		s.foreignTurn = true
		return initOfAnother
	}
	return initOutside
}

func (s *stepState) echo(uuid string) {
	if uuid == s.input.uuid {
		s.input.started, s.input.taken = true, true
	}
}

func (s *stepState) commandsResult(res resultLine) bool {
	if s.commandResult && !s.namesInput(res.user, res.inputs.named) {
		s.commandResult = false
		return true
	}
	return false
}

func (s *stepState) anotherTurnEnded(res resultLine) {
	s.foreignTurn = false
	if !s.input.hasDeferred {
		s.input.deferred, s.input.hasDeferred = res, true
	}
}
