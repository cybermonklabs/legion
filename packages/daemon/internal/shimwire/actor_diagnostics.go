package shimwire

const (
	TypeActorStoreCheck       = "actor_store_check"
	TypeActorRoleRebind       = "actor_role_rebind"
	TypeActorDiagnosticResult = "actor_diagnostic_result"
)

type ActorStoreCheck struct {
	ID        string                `json:"id"`
	Session   string                `json:"session"`
	FrontDoor string                `json:"frontDoor"`
	Arguments []string              `json:"arguments"`
	Launcher  bool                  `json:"launcher,omitempty"`
	Binding   *LauncherActorBinding `json:"binding,omitempty"`
}

type ActorRoleRebind struct {
	ID                string               `json:"id"`
	ProcessGeneration uint64               `json:"processGeneration"`
	Binding           LauncherActorBinding `json:"binding"`
}

type ActorDiagnosticResult struct {
	ID    string `json:"id"`
	Error string `json:"error,omitempty"`
}

func (ActorStoreCheck) FrameType() string       { return TypeActorStoreCheck }
func (ActorRoleRebind) FrameType() string       { return TypeActorRoleRebind }
func (ActorDiagnosticResult) FrameType() string { return TypeActorDiagnosticResult }

func (f ActorStoreCheck) MarshalJSON() ([]byte, error) {
	type plain ActorStoreCheck
	return marshalFrame(f.FrameType(), plain(f))
}
func (f ActorRoleRebind) MarshalJSON() ([]byte, error) {
	type plain ActorRoleRebind
	return marshalFrame(f.FrameType(), plain(f))
}
func (f ActorDiagnosticResult) MarshalJSON() ([]byte, error) {
	type plain ActorDiagnosticResult
	return marshalFrame(f.FrameType(), plain(f))
}
