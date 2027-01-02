# part 6, step 1: the two readings (sessionpath.WouldAdmit, sessionlist.WouldHold)
import os
os.chdir(os.environ.get('ROOT','/legion/scratch/tmp/impl/w-login')+'/packages/envoy/internal/cipher')
def rd(p): return open(p).read()
def wr(p,s): open(p,'w').write(s)
def sub(s,a,b,n=1):
    assert s.count(a)==n,(a,s.count(a)); return s.replace(a,b)
P='sessionpath/store.go'; s=rd(P)
s=sub(s,'''		path, link := stored.path, stored.link
		judged := rules.judge(l, path)
		if judged.refused != "" {
			return Admission{}, &Refused{Code: judged.refused}, nil
		}
		var kept bool
''','''		admission, refused := rules.admission(l, stored)
		if refused != nil {
			return Admission{}, refused, nil
		}
		var kept bool
''')
s=sub(s,'''			if path == "" {
				path, link = l.firstPath(), logindb.NewID()
			}
			kept, err = s.storeFirst(ctx, l, path, link, programs)
''','''			if admission.Link == "" {
				admission.Link = logindb.NewID()
			}
			kept, err = s.storeFirst(ctx, l, admission.Path, admission.Link, programs)
''')
s=sub(s,'''			return Admission{Path: path, Link: link, TwoSubscribes: judged.problem == ProgramTooOld}, nil, nil
		}
	}
}
''','''			return admission, nil, nil
		}
	}
}

func (r Rules) admission(l Login, stored storedPath) (Admission, *Refused) {
	judged := r.judge(l, stored.path)
	if judged.refused != "" {
		return Admission{}, &Refused{Code: judged.refused}
	}
	path := stored.path
	if path == "" {
		path = l.firstPath()
	}
	return Admission{Path: path, Link: stored.link, TwoSubscribes: judged.problem == ProgramTooOld}, nil
}

// WouldAdmit answers what Admit would answer now, and stores and locks nothing. Where Admit would store a new path, it
// answers that path without a link.
func (s Store) WouldAdmit(ctx context.Context, rules Rules, l Login) (Admission, *Refused, error) {
	if rules.Offer == Restoring {
		return Admission{}, &Refused{Code: RefusedTryAgain}, nil
	}
	ctx, end, err := logindb.Ask(ctx)
	if err != nil {
		return Admission{}, nil, fmt.Errorf("sessionpath: read the stored path: %w", err)
	}
	defer end()
	now, err := s.rowAndNewestChange(ctx, l.Session, "", nil)
	if err != nil {
		return Admission{}, nil, err
	}
	stored := now.row
	if !now.found {
		if stored.path, stored.link, err = withoutARow(now.newest); err != nil {
			return Admission{}, nil, err
		}
	}
	admission, refused := rules.admission(l, stored)
	return admission, refused, nil
}

// PrepareWouldAdmit prepares the statement of WouldAdmit on conn, as PrepareAdmit does those of Admit.
func (s Store) PrepareWouldAdmit(ctx context.Context, conn *pgx.Conn) error {
	statement := s.selectRowAndNewestChange()
	if _, err := conn.Prepare(ctx, statement, statement); err != nil {
		return fmt.Errorf("sessionpath: prepare the statement of a login that stores nothing: %w", err)
	}
	return nil
}
''')
wr(P,s)
P='sessionlist/sessionlist.go'; s=rd(P)
s=sub(s,'''func (s Store) store(ctx context.Context, session string, l List, lasts''','''func (s Store) wouldHoldStatement() string {
	return `select held.id, held.projects <> $2, held.access <> $3, held.identity <> $4, held.ends_at <= clock_timestamp()
			or exists (select from ` + s.looks() + ` look where look.session = held.session and look.stamp = held.stamp and look.finished_at is not null)
		from ` + s.table() + ` as held where held.session = $1`
}

// PrepareWouldHold prepares the statement of WouldHold on conn, as PrepareHold does those of Hold.
func (s Store) PrepareWouldHold(ctx context.Context, conn *pgx.Conn) error {
	statement := s.wouldHoldStatement()
	if _, err := conn.Prepare(ctx, statement, statement); err != nil {
		return fmt.Errorf("sessionlist: prepare the statement of a login that stores nothing: %w", err)
	}
	return nil
}

// WouldHold answers what Hold would answer now, and stores and locks nothing. Where Hold would give l a new id, it
// answers neither an id nor a part that differs.
func (s Store) WouldHold(ctx context.Context, session string, l List, _ time.Duration) (id string, differs []string, err error) {
	ctx, end, err := logindb.Ask(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("sessionlist: read the session's list: %w", err)
	}
	defer end()
	var projects, access, identity, givesWay bool
	err = s.Pool.QueryRow(ctx, s.wouldHoldStatement(), session, l.projects(), l.Access, l.Identity).Scan(&id, &projects, &access, &identity, &givesWay)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil, nil
	case err != nil:
		return "", nil, fmt.Errorf("sessionlist: read the session's list: %w", err)
	}
	differs = parts(projects, access, identity)
	switch {
	case differs == nil:
		return id, nil, nil
	case givesWay:
		return "", nil, nil
	}
	return "", differs, nil
}

func (s Store) store(ctx context.Context, session string, l List, lasts''')
s=sub(s,'''		return nil, fmt.Errorf("sessionlist: read the session's list: %w", err)
	}
	var differs []string
	for _, part''','''		return nil, fmt.Errorf("sessionlist: read the session's list: %w", err)
	}
	return parts(projects, access, identity), nil
}

func parts(projects, access, identity bool) []string {
	var differs []string
	for _, part''')
s=sub(s,'''			differs = append(differs, part.name)
		}
	}
	return differs, nil
}
''','''			differs = append(differs, part.name)
		}
	}
	return differs
}
''')
wr(P,s)
