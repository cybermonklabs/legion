package api

type server struct{}

func (s *server) createIssueFrom(query func(string, ...any)) {
	query("select status from issues where key = $1 for share") // want `^ownerlocks: the statement in server\.createIssueFrom takes a row lock on`
	func() {
		query("select status from issues where key = $1 for key share") // want `^ownerlocks: the statement in server\.createIssueFrom takes a row lock on`
	}()
	query("select key from issues where key = $1 for update") // want `^ownerlocks: the statement in server\.createIssueFrom locks a row of`
}

func (s *server) createChild(query func(string, ...any)) {
	query("select status from issues where key = $1 for share") // want `^ownerlocks: the statement in server\.createChild takes a row lock on`
}
