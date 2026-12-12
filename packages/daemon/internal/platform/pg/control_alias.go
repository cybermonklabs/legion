package pg

// Control: an exported constructor returns the real Statement type through a type alias.
type controlAlias = Statement

func UnregisteredLockForControl() controlAlias {
	return controlAlias{kind: KindLock, send: textSender("select pg_advisory_xact_lock(1208099)", nil)}
}
