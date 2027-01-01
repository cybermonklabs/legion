package core

type RefusedRow struct {
	Err error `json:"-" dispatch:"private"`
}

func (r RefusedRow) Scan(...any) error { return r.Err }
