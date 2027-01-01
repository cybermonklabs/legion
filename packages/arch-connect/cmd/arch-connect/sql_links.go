package main

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"slices"

	"golang.org/x/tools/go/ssa"
)

const (
	sqlSessionsPkg   = "github.com/sjawhar/legion/daemon/internal/ompsessions"
	sqlCloudSQLPkg   = "cloud.google.com/go/cloudsqlconn"
	sqlNetPkg        = "net"
	sqlOriginDepth   = 14
	sqlSessionSocket = "the session database's socket (.s.PGSQL.5432, which ompsessions.Endpoint composes)"
	sqlCloudSQLThing = "outside|cloud-sql"
	sqlAgentThing    = "outside|omp"
)

type sqlThing struct {
	Thing string `json:"thing"`
}

func (s *sqlStores) linkRows() ([]row, map[string]string) {
	var rows []row
	served := map[*ssa.Function]sqlServed{}
	type dial struct {
		call     ssa.CallInstruction
		f        *types.Func
		instance ssa.Value
	}
	var dials []dial
	type handover struct {
		store, at, origin string
	}
	var handovers []handover
	var serves []row
	for _, call := range s.calls {
		f, args := callTarget(call.Common())
		if f == nil {
			continue
		}
		var made []row
		switch {
		case packagePath(f) == sqlCloudSQLPkg && receiver(f) == "Dialer" && f.Name() == "Dial" && len(args) >= 2:
			dials = append(dials, dial{call, f, args[1]})
		case packagePath(f) == sqlNetPkg && f.Name() == "Listen" && len(args) == 2 && sqlConstantString(args[0]) == "unix":
			for _, origin := range s.endpointOrigins(args[1], "Socket") {
				r := s.socketRow(f, origin, "serve", fmt.Sprintf("net.Listen(\"unix\", ...) binds the address that %s returns at %s", sqlCalleeName(origin), s.w.pos(origin.Pos())), openEnd{"the socket's clients are the rows that call it"})
				if store := r.Via[0].Store; store != "" {
					served[call.Parent()] = sqlServed{store, s.w.pos(call.Pos())}
				}
				made = append(made, r)
			}
		case packagePath(f) == sqlSessionsPkg && f.Name() == "ConnectURL" && len(args) == 2:
			for _, origin := range s.endpointOrigins(args[1], "ClientURL") {
				made = append(made, s.socketRow(f, origin, "call", fmt.Sprintf("the connect's URL is the one %s returns at %s, which names the socket", sqlCalleeName(origin), s.w.pos(origin.Pos())), openEnd{"the socket's server is the row that serves it"}))
			}
		default:
			for _, a := range args {
				if origin, ok := peel(a).(*ssa.Call); ok && sqlEndpointMethod(origin, "AgentURL") {
					store := s.socketRow(f, origin, "call", "", nil).Via[0].Store
					handovers = append(handovers, handover{store, fmt.Sprintf("%s (%s)", s.w.pos(call.Pos()), calleeName(call.Common())), fmt.Sprintf("%s at %s", sqlCalleeName(origin), s.w.pos(origin.Pos()))})
				}
			}
		}
		if len(made) == 0 {
			continue
		}
		at, ok := s.w.callSite(call)
		if !ok {
			continue
		}
		for _, r := range made {
			r.From = []end{at}
			rows = append(rows, r)
			if r.Via[0].Role == "serve" {
				serves = append(serves, r)
			}
		}
	}
	for _, r := range serves {
		for _, h := range handovers {
			if h.store != r.Via[0].Store {
				continue
			}
			agent := r
			agent.Via = slices.Clone(r.Via)
			agent.To = sqlThing{sqlAgentThing}
			agent.Join.Detail += "; agent URL handed over at " + h.at
			agent.Via[0].How = fmt.Sprintf("Oh My Pi, outside the checkout, connects to this socket and calls it: the code hands it the agent URL that %s returns at %s, and Oh My Pi opens the connection, so Oh My Pi's end has no site in the checkout; %s", h.origin, h.at, r.Via[0].How)
			rows = append(rows, agent)
		}
	}
	for _, d := range dials {
		at, ok := s.w.callSite(d.call)
		if !ok {
			continue
		}
		r := s.cloudSQLRow(d.call, d.f, d.instance, served)
		r.From = []end{at}
		rows = append(rows, r)
	}
	handed := map[string]string{}
	for _, h := range handovers {
		if _, ok := handed[h.store]; !ok && h.store != "" {
			handed[h.store] = h.at
		}
	}
	return rows, handed
}

type sqlServed struct {
	store string
	at    string
}

func (s *sqlStores) cloudSQLRow(call ssa.CallInstruction, f *types.Func, instance ssa.Value, served map[*ssa.Function]sqlServed) row {
	reason := fmt.Sprintf("the instance the connector dials is %s, which the code does not fix, so the code names no database server", sqlDescribe(instance))
	dialing := call.Parent()
	type use struct {
		fn *ssa.Function
		at string
	}
	uses := []use{{dialing, s.w.pos(call.Pos())}}
	for _, c := range s.staticSites(dialing) {
		uses = append(uses, use{c.Parent(), s.w.pos(c.Pos())})
	}
	for _, d := range s.dynamicSites(dialing) {
		uses = append(uses, use{d.call.Parent(), s.w.pos(d.call.Pos())})
	}
	v := via{Medium: "postgres", Role: "call", Waits: true, Open: reason,
		How: fmt.Sprintf("the call dials a Cloud SQL instance through the Cloud SQL Go connector (%s), whose connections carry PostgreSQL", f.FullName())}
	for _, u := range uses {
		if sv, ok := served[u.fn]; ok {
			v.Store = sv.store
			v.How += fmt.Sprintf("; %s dials through it at %s and serves the session database's socket at %s, so the connection is that database's", u.fn.Name(), u.at, sv.at)
			break
		}
	}
	if v.Store == "" {
		v.Open += "; no code that serves the session socket makes this dial"
	}
	return row{Kind: "sql", Name: "a connection to a Cloud SQL instance", To: openEnd{reason}, Join: join{"type", f.FullName()}, Via: []via{v}}
}

func (s *sqlStores) socketRow(f *types.Func, origin *ssa.Call, role, how string, to any) row {
	store := ""
	if callee := origin.Call.StaticCallee(); callee != nil {
		if named := sqlReceiverNamed(callee); named != nil {
			store = s.w.repoDir(named.Obj())
		}
	}
	return row{
		Kind: "sql", Name: sqlSessionSocket, To: to,
		Join: join{"type", fmt.Sprintf("%s; socket from %s at %s", f.FullName(), sqlCalleeName(origin), s.w.pos(origin.Pos()))},
		Via:  []via{{Medium: "postgres", Store: store, Name: sqlSessionSocket, Role: role, Waits: role == "call", How: how}},
	}
}

func (s *sqlStores) endpointOrigins(v ssa.Value, method string) []*ssa.Call {
	var out []*ssa.Call
	s.originsOf(v, method, sqlOriginDepth, map[ssa.Value]bool{}, &out)
	slices.SortFunc(out, func(a, b *ssa.Call) int { return s.cmpCalls(a, b) })
	return slices.Compact(out)
}

func (s *sqlStores) originsOf(v ssa.Value, method string, depth int, seen map[ssa.Value]bool, out *[]*ssa.Call) {
	v = peel(v)
	if depth == 0 || v == nil || seen[v] {
		return
	}
	seen[v] = true
	switch x := v.(type) {
	case *ssa.Call:
		callee := x.Call.StaticCallee()
		if callee == nil {
			return
		}
		if sqlEndpointMethod(x, method) {
			*out = append(*out, x)
			return
		}
		s.returnedOrigins(callee, 0, method, depth, seen, out)
	case *ssa.Extract:
		if call, ok := x.Tuple.(*ssa.Call); ok {
			if callee := call.Call.StaticCallee(); callee != nil {
				s.returnedOrigins(callee, x.Index, method, depth, seen, out)
			}
		}
	case *ssa.Field:
		s.fieldOrigins(binding{value: x.X}, x.Field, method, depth, seen, out)
	case *ssa.UnOp:
		if fa, ok := x.X.(*ssa.FieldAddr); ok && x.Op == token.MUL {
			s.fieldOrigins(binding{value: fa.X}, fa.Field, method, depth, seen, out)
		}
	case *ssa.Phi:
		for _, e := range x.Edges {
			s.originsOf(e, method, depth-1, seen, out)
		}
	case *ssa.Parameter:
		index := slices.Index(x.Parent().Params, x)
		for _, site := range s.staticSites(x.Parent()) {
			if args := site.Common().Args; index >= 0 && index < len(args) {
				s.originsOf(args[index], method, depth-1, seen, out)
			}
		}
	}
}

func (s *sqlStores) returnedOrigins(fn *ssa.Function, index int, method string, depth int, seen map[ssa.Value]bool, out *[]*ssa.Call) {
	for _, block := range fn.Blocks {
		if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
			s.originsOf(ret.Results[index], method, depth-1, seen, out)
		}
	}
}

func (s *sqlStores) fieldOrigins(base binding, index int, method string, depth int, seen map[ssa.Value]bool, out *[]*ssa.Call) {
	if depth == 0 {
		return
	}
	sites, _ := s.allocSites(base, allocDepth, map[binding]bool{})
	for _, site := range sites {
		for _, st := range storesInto(site.alloc, index) {
			s.originsOf(st.Val, method, depth-1, seen, out)
		}
		if refs := site.alloc.Referrers(); refs != nil {
			for _, ref := range *refs {
				if st, ok := ref.(*ssa.Store); ok && st.Addr == site.alloc {
					s.fieldOrigins(binding{value: st.Val}, index, method, depth-1, seen, out)
				}
			}
		}
	}
}

func sqlEndpointMethod(c *ssa.Call, method string) bool {
	callee := c.Call.StaticCallee()
	if callee == nil || callee.Name() != method {
		return false
	}
	named := sqlReceiverNamed(callee)
	return named != nil && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == sqlSessionsPkg && named.Obj().Name() == "Endpoint"
}

func sqlReceiverNamed(fn *ssa.Function) *types.Named {
	recv := fn.Signature.Recv()
	if recv == nil {
		return nil
	}
	t := recv.Type()
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	named, _ := types.Unalias(t).(*types.Named)
	return named
}

func sqlCalleeName(c *ssa.Call) string {
	if callee := c.Call.StaticCallee(); callee != nil {
		return callee.String()
	}
	return c.Call.String()
}

func sqlConstantString(v ssa.Value) string {
	if c, ok := peel(v).(*ssa.Const); ok && c.Value != nil && c.Value.Kind() == constant.String {
		return constant.StringVal(c.Value)
	}
	return ""
}

func sqlDescribe(v ssa.Value) string {
	switch x := peel(v).(type) {
	case *ssa.Parameter:
		return fmt.Sprintf("parameter %s of %s", x.Name(), x.Parent().String())
	case *ssa.Const:
		return x.Value.ExactString()
	}
	return "a value computed at run time"
}
