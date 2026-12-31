//go:build linux

package holddriver

import (
	"net/netip"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
)

const physicallyBoundReportRefusal = "physically-bound-report-refusal"

// reportConnection is exactly one connection named by the command's own report.
// The account is required even when its explicitly quoted value is empty ($G).
type reportConnection struct {
	ServerName, Pod, ServerID string
	CID                       uint64
	Name, User, Account       string
}

func reportFinding(stderr string) (reportConnection, bool) {
	var c reportConnection
	finding, ok := bucketsRestoreFinding(stderr)
	if !ok {
		return c, false
	}
	described, ok := strings.CutPrefix(finding, "report: a connection other than the caller's and the auth service's stayed listed across two readings: server ")
	if !ok {
		return c, false
	}
	server, rest, ok := strings.Cut(described, ") cid ")
	if !ok {
		return c, false
	}
	c.ServerName, c.Pod, c.ServerID, ok = describedServer(server)
	if !ok {
		return c, false
	}
	cid, rest, ok := strings.Cut(rest, " name ")
	if !ok {
		return c, false
	}
	var err error
	c.CID, err = strconv.ParseUint(cid, 10, 64)
	if err != nil || c.CID == 0 || strconv.FormatUint(c.CID, 10) != cid {
		return c, false
	}
	values := []*string{&c.Name, &c.User, &c.Account}
	for i, field := range values {
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil || !strings.HasPrefix(quoted, `"`) {
			return c, false
		}
		*field, err = strconv.Unquote(quoted)
		if err != nil {
			return c, false
		}
		rest = rest[len(quoted):]
		if i < 2 {
			separator := " user "
			if i == 1 {
				separator = " account "
			}
			rest, ok = strings.CutPrefix(rest, separator)
			if !ok {
				return c, false
			}
		}
	}
	return c, rest == "" && c.Name != "" && c.User != ""
}

func reportProbesRefused(windows []authorizationWindow, supplied map[uint64]bool) bool {
	held := 0
	for _, w := range windows {
		if undecidedReconnect(w, supplied) {
			continue
		}
		if !w.Complete || w.Error != "" || w.Result.Unattributed != "" {
			return false
		}
		if w.Kind != dialobserve.Probe || w.RowPhase == "prepare" {
			if replica := windowAdmission(w); replica == "" || replica != w.Replica ||
				w.Result.Answer != dialobserve.AnswerPONG || w.Result.Error != "" {
				return false
			}
			continue
		}
		switch w.RowPhase {
		case "held":
			held++
			if w.Result.Answer != dialobserve.AnswerError || w.Result.Error == "" ||
				len(w.Deltas) != len(authReplicas) || w.Deltas[awareReplica] == nil || w.Deltas[unawareReplica] == nil ||
				(w.Replica != awareReplica && w.Replica != unawareReplica) ||
				decisionDelta(w.Deltas, w.Replica, "service", "refused", "held") != 1 ||
				replicaTotalDelta(w.Deltas, awareReplica)+replicaTotalDelta(w.Deltas, unawareReplica) != 1 {
				return false
			}
		default:
			return false
		}
	}
	return held > 0
}

// reportLiveConnection requires a complete single-page live reading. A missing
// page or any duplicate CID cannot identify one connection unambiguously.
func reportLiveConnection(c reportConnection, page writerhold.Connz) (writerhold.ConnInfo, bool) {
	if page.ServerID != c.ServerID || page.Offset != 0 || page.Limit < 1 ||
		page.Total != len(page.Connections) || page.Total > page.Limit {
		return writerhold.ConnInfo{}, false
	}
	seen := make(map[uint64]bool, len(page.Connections))
	var found writerhold.ConnInfo
	for _, conn := range page.Connections {
		if conn.CID == 0 || seen[conn.CID] {
			return writerhold.ConnInfo{}, false
		}
		seen[conn.CID] = true
		if conn.CID == c.CID {
			found = conn
		}
	}
	return found, found.CID == c.CID && found.Name == c.Name &&
		found.AuthorizedUser == c.User && found.Account == c.Account
}

func reportClientEndpoint(conn writerhold.ConnInfo) (netip.AddrPort, bool) {
	ip, err := netip.ParseAddr(conn.IP)
	if err != nil || !ip.Is4() || !ip.IsLoopback() || conn.Port < 1 || conn.Port > 65535 {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(ip, uint16(conn.Port)), true
}

func reportGenerationStable(o reportSocketOwnership) bool {
	id := o.Expected
	return o.Err == nil && id.Name != "" && id.PID > 0 && id.StartTicks != 0 && id.Generation != 0 &&
		o.Before == id && o.After == id
}

func physicallyBoundReport(stderr string, o *reportRefusalObservation) bool {
	c, ok := reportFinding(stderr)
	if !ok || o == nil || o.ConnzErr != nil || o.ConnzPhase != "held" ||
		o.ExpectedUser == "" || o.ExpectedName == "" || c.User != o.ExpectedUser ||
		c.Account != o.ExpectedAccount || c.Name != o.ExpectedName ||
		!o.Server.IsValid() || !o.Server.Addr().Is4() || !o.Server.Addr().IsLoopback() || o.Server.Port() == 0 ||
		!reportGenerationStable(o.Unaware) || !reportGenerationStable(o.Aware) ||
		o.Unaware.Expected.PID == o.Aware.Expected.PID {
		return false
	}
	conn, ok := reportLiveConnection(c, o.Connz)
	if !ok {
		return false
	}
	client, ok := reportClientEndpoint(conn)
	if !ok {
		return false
	}
	matches := 0
	for _, socket := range o.Unaware.Sockets {
		if socket.Local == client && socket.Remote == o.Server && socket.Inode != 0 && socket.State == "01" {
			matches++
		}
	}
	if matches != 1 {
		return false
	}
	for _, socket := range o.Aware.Sockets {
		if socket.Local == client && socket.Remote == o.Server {
			return false
		}
	}
	return true
}
