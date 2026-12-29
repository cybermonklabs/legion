package core

type ServerSessionsState struct {
	SessionRecords SessionRecords `json:"-" dispatch:"private"`
}
