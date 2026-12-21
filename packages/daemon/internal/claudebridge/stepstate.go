package claudebridge

import "slices"

// stepState is the open step's input, a turn that runs ahead of it, and the block of a slash
// command Claude Code runs. Its methods are the step-end rules, which read and change all of it
// but three fields the bridge keeps on the input for its reads of the transcript and its takes
// (nativeStep's models, seek and rowTaken): begin sets models, the bridge writes seek and rowTaken
// itself, and no rule reads them. Every reader of Claude Code's lines decides a step's end by these
// rules: the loop's handlers as they act on a line, and a stop's held read (heldRead) on the lines
// held behind their records.
type stepState struct {
	// A nonempty input.uuid is a step the bridge wrote and has not finished. A turn Claude Code
	// starts by itself has no such step, and its result ends that turn and releases queued input.
	input nativeStep
	// foreignTurn is a turn of another input, or one Claude Code started by itself, running while
	// the step's input waits: its init came during the step and its result has not (systemInit).
	foreignTurn bool
	// command is the command_uuid of the newest `started` row, for a slash command Claude Code runs
	// for a mod of the plugin's ($.command.run). A row of that same non-empty command_uuid in
	// any state but `started` clears it to "", and a later `started` row replaces it, except a row
	// whose command_uuid is the open step's input or a frame the bridge wrote, which changes nothing
	// and owes nothing; nothing else changes it, so it stays set when the closing row never comes
	// (commandLifecycle). A command writes a block of its own on the same stream — a `system`
	// `init` of its own and a `result` of its own, between the `command_lifecycle` rows that open
	// and close it — and neither is a turn's. Its `started` row owes one allowance for each
	// (commandInit, commandResult), and the command's init and result each spend one: that init
	// starts no turn (systemInit), and that result ends no step and no turn (result). Once an
	// allowance is spent, a later line of its kind is handled as any other is, even when the
	// closing row never comes.
	command string
	// commandInit and commandResult are that block's own `init` and its own `result`, still
	// owed: a `started` row that replaces command owes one of each, since the recorded block holds
	// exactly one of each between its two rows (testdata/command-block.jsonl), and the first such
	// line after it spends it. The row that closes the block, of the same command_uuid and any
	// state but `started` (commandLifecycle), spends both. This is the whole of what a block whose
	// closing row never came costs the bridge: one init and one result, not every one after them.
	commandInit, commandResult bool
	// gen counts each begin and clear of the step and each end of its input. Beside the lines a
	// held read has applied to its copy (heldRead), only these change the step: a begin or clear
	// comes of no line, and the loop's drop of a stop's frames, when it acts on a cancel's answer,
	// a cancelled row or a prompt check's result, ends the input or clears the step. A copy of
	// another generation is made again.
	gen uint64
}

func (s *stepState) stepping() bool { return s.input.uuid != "" }

// begin opens a step of the frame or user message the bridge writes under the native identity
// input; models is the capture's count of model requests then (nativeStep.models).
func (s *stepState) begin(input string, models uint64) {
	s.input = nativeStep{uuid: input, models: models}
	s.gen++
}

// clear ends the open step, and with it any turn that ran ahead of the step's input.
func (s *stepState) clear() {
	s.input = nativeStep{}
	s.foreignTurn = false
	s.gen++
}

// namesInput is whether a line naming user (user_message_uuid) and users (user_message_uuids)
// names the open step's input.
func (s *stepState) namesInput(user string, users []string) bool {
	return s.input.uuid != "" && (user == s.input.uuid || slices.Contains(users, s.input.uuid))
}

// anotherTurns is whether a result naming user and users is another turn's while the step is
// open: it names other inputs and not the step's, or names none before the input started. A hook
// may remove an input before any echo; once its final row has come (nativeStep.ended), the next
// result ends the step whatever it names. A Claude Code that predates command_lifecycle rows
// (writesLifecycle) never reports its input started, so a result of its that names no input is the
// step's own. version is Claude Code's.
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

// stepRow is what a command_lifecycle row is to the step (lifecycle).
type stepRow int

const (
	// rowNone changes nothing of the step.
	rowNone stepRow = iota
	// rowInputStarted is the input's started row.
	rowInputStarted
	// rowInputEnded is the input's final row, which inputEnds reads.
	rowInputEnded
	// rowCommand opened or closed a command's block.
	rowCommand
)

// lifecycle reads a command_lifecycle row of command in state (commandLifecycle). offered is
// whether command is a frame the bridge wrote.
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

// inputEnds reads the end of the open step's input (inputEnded), and answers the result of
// another turn it ends the step with, and whether it does (inputEnd).
func (s *stepState) inputEnds() (resultLine, bool) {
	s.input.ended = true
	s.gen++
	return s.inputEnd()
}

// inputEnd is the result of another turn that the end of the open step's input ends the step
// with, and whether one does: the first one held for the step (anotherTurnEnded), unless the
// input was echoed (taken), whose own result still follows its end.
func (s *stepState) inputEnd() (resultLine, bool) {
	if !s.input.hasDeferred || s.input.taken {
		return resultLine{}, false
	}
	return s.input.deferred, true
}

// unrunStepEnd is how the open step ends where Claude Code dropped every frame of it unrun at a
// stop's cancels (unrunEnd).
type unrunStepEnd int

const (
	// unrunOpen leaves the step open: no step is open, or a turn ran on it, whose own result ends
	// it.
	unrunOpen unrunStepEnd = iota
	// unrunAtResult ends the step as its input's final row does (inputEnds): a turn of another
	// input or of Claude Code's own ran ahead of the frames, and its result, held for the step or
	// still to come, ends it.
	unrunAtResult
	// unrunNow ends the step at the drop: no turn ran on it, so no result will end it.
	unrunNow
)

// unrunEnd is how the open step ends where Claude Code dropped every frame of it unrun
// (endUnrunStep).
func (s *stepState) unrunEnd() unrunStepEnd {
	switch {
	case !s.stepping() || s.input.initialized:
		return unrunOpen
	case s.foreignTurn || s.input.hasDeferred:
		return unrunAtResult
	}
	return unrunNow
}

// stepInit is whose an init is (init).
type stepInit int

const (
	// initOutside is an init with no step of the bridge's open.
	initOutside stepInit = iota
	// initOfCommand is the init the open command block owes.
	initOfCommand
	// initOfStep is the open step's own.
	initOfStep
	// initOfAnother is another input's or Claude Code's own while the step's input waits.
	initOfAnother
)

// init reads an init naming users (systemInit), and answers whose it is.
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

// echo reads an echo, or a result's take, of uuid (echoed).
func (s *stepState) echo(uuid string) {
	if uuid == s.input.uuid {
		s.input.started, s.input.taken = true, true
	}
}

// commandsResult is whether res is the result the open command block owes, which it spends
// (result).
func (s *stepState) commandsResult(res resultLine) bool {
	if s.commandResult && !s.namesInput(res.user, res.inputs.named) {
		s.commandResult = false
		return true
	}
	return false
}

// anotherTurnEnded reads res, another turn's result (anotherTurnsResult): it holds the first such
// result for the step.
func (s *stepState) anotherTurnEnded(res resultLine) {
	s.foreignTurn = false
	if !s.input.hasDeferred {
		s.input.deferred, s.input.hasDeferred = res, true
	}
}
