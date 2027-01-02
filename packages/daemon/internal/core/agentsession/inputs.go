package agentsession

func input(s State, e Input) (State, []Effect) {
	if !e.Wake {
		return s, nil
	}
	waiting := appendInt(s.Waiting, e.Seq)
	if s.Phase != Idle || workBlocked(s) {
		s.Waiting = waiting
		return s, nil
	}
	return startTurn(s, waiting)
}

func appendInt(xs []int64, x int64) []int64 {
	out := make([]int64, len(xs), len(xs)+1)
	copy(out, xs)
	return append(out, x)
}

func concatInts(a, b []int64) []int64 {
	if len(a)+len(b) == 0 {
		return nil
	}
	out := make([]int64, 0, len(a)+len(b))
	return append(append(out, a...), b...)
}
