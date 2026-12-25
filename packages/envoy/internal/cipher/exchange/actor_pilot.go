package exchange

// ActorPilot pins one Google account and its signed subject to one actor and session. Person and
// Project are what its registrar may grant a binding; each token carries its binding's own grant.
type ActorPilot struct {
	Account, Subject, ActorUID, Registrar, Owner string
	Session, Person, Project                     string
}

func (p ActorPilot) Principal() string { return "google:" + p.Account }
