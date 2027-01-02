package core

type ServerSessionsState struct {
	SessionRecords sessionRecords `json:"-" dispatch:"private"`
}
