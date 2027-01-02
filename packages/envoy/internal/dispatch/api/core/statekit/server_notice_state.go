package statekit

type ServerNoticeState struct {
	EscapeNoticeParties func(string) string `json:"-" dispatch:"private"`
}
