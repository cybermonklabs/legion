package exchange

// ActorPilot pins one Google account and its signed subject to one actor. The session, person,
// and project come from the account's exchange entry, not from the owner or the actor.
type ActorPilot struct {
	Account, Subject, ActorUID, Registrar, Owner string
	Session, Person, Project                     string
}

type ActorRegistrar struct {
	Owner   string
	Project string
}

func (p ActorPilot) Principal() string { return "google:" + p.Account }
