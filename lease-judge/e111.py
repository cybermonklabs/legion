import sys; sys.path.insert(0,'/legion/scratch/tmp/t9024'); from edlib import ed
F='/legion/scratch/tmp/t9024/plan360/endings/late/late_orders_test.go'
ed(F,
('	lastNamed *native.RoleLeaseHolder\n','	lastNamed *native.RoleLeaseHolder\n	// sawYield is when the last read went out that named a holder who does not keep the role, and refusedAt the last refused claim.\n	sawYield, refusedAt time.Time\n'),
('					p.o.lastNamed = h\n','''					p.o.lastNamed = h
					if p.c.q.Verb == native.RoleCallVerbClaim {
						p.o.refusedAt = p.c.q.At
					} else if yields(h) {
						p.o.sawYield = p.c.q.At
					}
'''),
('	case !o.wish.open && o.known.isOther() && !(byForce && o.wish.goesOn):\n','	case !o.wish.open && o.known.isOther() && !(byForce && o.wish.goesOn) && !(yields(o.lastNamed) || o.sawYield.After(o.refusedAt)):\n'),
('a.HolderEpoch > was.top || !was.over || c.q.At.Before(was.since) {\n		return\n	}\n','''a.HolderEpoch > was.top || !was.over || c.q.At.Before(was.since) {
		return
	}
	if calls := o.callsAt[native.RoleCallVerbRelease]; len(calls) > 0 && calls[len(calls)-1].After(c.q.At) {
		return
	}
'''),
('	comes  chan struct{}\n	served bool\n','	comes  chan struct{}\n	served bool\n	// leftOut says that a later read has gone beside this one: its answer may be left out, and it keeps no place.\n	leftOut bool\n'),
('time.Since(o.superAt) < 5*time.Second || time.Since(o.deniedAt) < 5*time.Second) {\n		return\n	}\n','''time.Since(o.superAt) < 5*time.Second || time.Since(o.deniedAt) < 5*time.Second) {
		for _, x := range o.open {
			x.leftOut = x.leftOut || x.q.Verb == native.RoleCallVerbRead
		}
		return
	}
'''),
('		if onHolder(x.q.Verb) && !x.settled && x.conn == conn','		if onHolder(x.q.Verb) && !x.settled && !x.leftOut && x.conn == conn'),
('last == nativeclient.WordHeld && o.wish.open && o.known.over && o.known.holder == nobodyKnown','last == nativeclient.WordHeld && o.lastSaid.kind == last && o.wish.open && o.known.over && o.known.holder == nobodyKnown'))
