package agentsession

func Step(s State, e Event) (State, []Effect) {
	return step(s, e, false)
}

func StepOwned(s *State, e Event) []Effect {
	next, effects := step(*s, e, true)
	*s = next
	return effects
}

func step(s State, e Event, reuseCalls bool) (State, []Effect) {
	if s.Lost {
		return s, nil
	}
	switch e := e.(type) {
	case Opened:
		s.Parent = e.Parent
		return s, nil
	case LeaseLost:
		s.Lost = true
		return s, nil
	case Recovered:
		return recovered(s, e)
	case ContextFull:
		return contextFull(s, e.Method)
	case CompactFailed:
		return compactFailed(s, e)
	case CompleteRefused:
		return completeRefused(s, e.Request)
	case RetryStops:
		return completeReadyStops(s)
	case ToolStarted:
		return toolStarted(advance(s, e.Seq), e, reuseCalls), nil
	case ToolResult:
		return toolResult(advance(s, e.Seq), e, reuseCalls)
	case LimitReached:
		return limitReached(s, e.Turn)
	}
	seq := seqOf(e)
	if seq <= s.Seq {
		return s, nil
	}
	s.Seq = seq
	switch e := e.(type) {
	case Input:
		return input(s, e)
	case TurnStarted:
		return turnStarted(s, e)
	case Reply:
		return reply(s, e, reuseCalls)
	case ToolPlanned:
		return toolPlanned(s, e, reuseCalls)
	case CancelRequested:
		return cancelRequested(s)
	case CancelApplied:
		return cancelApplied(s, e)
	case TurnEnded:
		return turnEnded(s, e)
	case Checkpoint:
		return completeReadyStops(checkpoint(s, e))
	case StopRequested:
		return stopRequested(s, e)
	case ChildrenStopping:
		return childrenStopping(s, e)
	case ChildStopped:
		return childStopped(s, e)
	case StopComplete:
		return stopComplete(s, e.Request)
	case HoldSet:
		return holdSet(s, e)
	case HoldReleased:
		return holdReleased(s, e)
	case ProcessesEnded:
		return processesEnded(s, e)
	case ProcessesLost:
		return processesLost(s, e)
	case CallsFenced:
		return callsFenced(s, e)
	case LaunchReserved:
		return launchReserved(s, e)
	case EvidenceAsked:
		return evidenceAsked(s, e)
	}
	return s, nil
}

func seqOf(e Event) int64 {
	switch e := e.(type) {
	case Input:
		return e.Seq
	case TurnStarted:
		return e.Seq
	case Reply:
		return e.Seq
	case ToolPlanned:
		return e.Seq
	case CancelRequested:
		return e.Seq
	case CancelApplied:
		return e.Seq
	case TurnEnded:
		return e.Seq
	case Checkpoint:
		return e.Seq
	case StopRequested:
		return e.Seq
	case ChildrenStopping:
		return e.Seq
	case ChildStopped:
		return e.Seq
	case StopComplete:
		return e.Seq
	case HoldSet:
		return e.Seq
	case HoldReleased:
		return e.Seq
	case ProcessesEnded:
		return e.Seq
	case ProcessesLost:
		return e.Seq
	case CallsFenced:
		return e.Seq
	case LaunchReserved:
		return e.Seq
	case EvidenceAsked:
		return e.Seq
	}
	return 0
}

func advance(s State, seq int64) State {
	if seq > s.Seq {
		s.Seq = seq
	}
	return s
}
