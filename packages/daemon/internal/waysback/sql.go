package waysback

// checkBlock returns the SQL of a way back to run inside the runner's transaction, its leading
// begin and trailing commit taken off, or a refusal that says why it cannot run there.
func checkBlock(block string) (sql, refusal string) {
	return "", ""
}

// asksForRestore returns the sentence of a migration's header that asks for the database to be
// restored, if one does.
func asksForRestore(sqlText string) (sentence string, asks bool) {
	return "", false
}
