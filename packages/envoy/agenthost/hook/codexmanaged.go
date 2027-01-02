package hook

type managedParent struct {
	Home            string
	SessionID       string
	ClaimToken      string
	Generation      int64
	UpdateDirectory string
}

func (r *Run) managedParent(session string) (*managedParent, error) { return nil, nil }

func readUpdateAnsweredMark(directory string) (*string, error) { return nil, nil }
