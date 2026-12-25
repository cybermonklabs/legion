//go:build linux

package holddriver

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/infra/writerhold/holdnative"
	"github.com/sjawhar/envoy/internal/bus"
)

// The expected name comes from a process-owned fixture connection before the
// command runs, never from the command finding that the detector must check.
type reportBindingFixture struct {
	unaware, aware      *brokerReplica
	name, user, account string
	err                 error
}

func (s *stack) inspectReportBroker(ctx context.Context, rep *brokerReplica) (holdnative.Identity, error) {
	if rep == nil || rep.proc == nil {
		return holdnative.Identity{}, fmt.Errorf("report binding has no declared broker process")
	}
	facts, err := rep.proc.Inspect(ctx)
	if err != nil {
		return holdnative.Identity{}, err
	}
	if facts.Identity != rep.id || facts.Digest != s.brokerDigest {
		return facts.Identity, fmt.Errorf("report binding broker identity or executable differs from the launched generation")
	}
	env := make(map[string]string, len(facts.Environment))
	for _, entry := range facts.Environment {
		key, value, _ := strings.Cut(entry, "=")
		env[key] = value
	}
	if env["BROKER_NATS_HOLD_READ"] != strconv.FormatBool(rep.holdRead) ||
		env["BROKER_NATS_SEED_FILE"] != s.callout.serviceFile ||
		env["BROKER_NATS_URLS"] != strings.Join(s.natsURLs(), ",") || env["BROKER_NATS_ACCOUNT"] != "" {
		return facts.Identity, fmt.Errorf("report binding broker configuration differs from its declared callout role (values withheld)")
	}
	return facts.Identity, nil
}

func (s *stack) reportFixture(ctx context.Context, pages map[string]writerhold.Connz) reportBindingFixture {
	var fixture reportBindingFixture
	if len(s.replicas) != 2 || s.callout.servicePublic == "" {
		fixture.err = fmt.Errorf("report binding requires both declared auth replicas and their configured public user")
		return fixture
	}
	for _, rep := range s.replicas {
		if _, err := s.inspectReportBroker(ctx, rep); err != nil {
			fixture.err = err
			return fixture
		}
		if rep.holdRead {
			fixture.aware = rep
		} else {
			fixture.unaware = rep
		}
	}
	if fixture.aware == nil || fixture.unaware == nil {
		fixture.err = fmt.Errorf("report binding requires one hold-aware and one unaware broker generation")
		return fixture
	}
	matches := 0
	for _, srv := range s.servers {
		remote := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), uint16(srv.clientPort))
		reading, err := fixture.unaware.proc.ReadTCP(ctx, fixture.unaware.id, remote)
		if err != nil {
			fixture.err = err
			return fixture
		}
		page := pages[srv.name]
		for _, conn := range page.Connections {
			name, _ := bus.CutConnectionBuild(conn.Name)
			if conn.AuthorizedUser != s.callout.servicePublic || conn.Account != "" || conn.Name == "" || strings.HasSuffix(name, " hold-aware") {
				continue
			}
			client, ok := reportClientEndpoint(conn)
			if !ok {
				continue
			}
			for _, socket := range reading.Sockets {
				if socket.Local != client || socket.Remote != remote || socket.State != "01" {
					continue
				}
				c := reportConnection{ServerID: page.ServerID, CID: conn.CID, Name: conn.Name, User: conn.AuthorizedUser, Account: conn.Account}
				if _, ok := reportLiveConnection(c, page); !ok || page.ServerID == "" {
					fixture.err = fmt.Errorf("unaware broker fixture connection has an incomplete or ambiguous connz reading")
					return fixture
				}
				matches++
				fixture.name = conn.Name
				fixture.user, fixture.account = conn.AuthorizedUser, conn.Account
			}
		}
	}
	if matches != 1 {
		fixture.err = fmt.Errorf("report binding identified %d process-owned unaware auth-service connections before the command, want exactly one", matches)
	}
	return fixture
}

// observeReportBinding runs only after a report finding. Row reads bracket the
// live monitor and kernel observations. No final row status supplies dial phase.
func (s *stack) observeReportBinding(ctx context.Context, stderr string, fixture reportBindingFixture) (o *reportRefusalObservation, evidence map[string]any) {
	finding, ok := reportFinding(stderr)
	if !ok {
		return nil, nil
	}
	o = &reportRefusalObservation{ExpectedUser: fixture.user, ExpectedAccount: fixture.account, ExpectedName: fixture.name}
	evidence = map[string]any{"finding": finding, "expected_user": o.ExpectedUser, "expected_account": o.ExpectedAccount, "expected_name": o.ExpectedName}
	defer func() {
		evidence["connz"], evidence["connz_phase"], evidence["server_endpoint"] = o.Connz, o.ConnzPhase, o.Server
		evidence["unaware"], evidence["aware"] = reportOwnershipEvidence(o.Unaware), reportOwnershipEvidence(o.Aware)
		if o.ConnzErr != nil {
			evidence["observation_error"] = o.ConnzErr.Error()
		}
	}()
	if fixture.err != nil {
		o.ConnzErr = fixture.err
		return o, evidence
	}
	o.Unaware.Expected, o.Aware.Expected = fixture.unaware.id, fixture.aware.id
	evidence["unaware_hold_read"], evidence["aware_hold_read"] = fixture.unaware.holdRead, fixture.aware.holdRead
	evidence["broker_digest"] = s.brokerDigest
	before := s.readHoldStatus(ctx, "")
	evidence["row_before"] = before
	if before.ExitCode != 0 || before.Phase != "held" || before.HoldID == "" {
		o.ConnzErr = fmt.Errorf("report binding could not read a held row before observation")
		return o, evidence
	}
	var err error
	o.Unaware.Before, err = s.inspectReportBroker(ctx, fixture.unaware)
	if err != nil {
		o.Unaware.Err = err
		return o, evidence
	}
	o.Aware.Before, err = s.inspectReportBroker(ctx, fixture.aware)
	if err != nil {
		o.Aware.Err = err
		return o, evidence
	}
	server := -1
	for i, srv := range s.servers {
		if srv.name == finding.Pod && srv.name == finding.ServerName {
			if server != -1 {
				o.ConnzErr = fmt.Errorf("report finding names an ambiguous declared server")
				return o, evidence
			}
			server = i
		}
	}
	if server == -1 {
		o.ConnzErr = fmt.Errorf("report finding does not name one declared server")
		return o, evidence
	}
	endpoint, stop, err := s.nativeHost.Reach(ctx, finding.Pod, writerhold.ClientPort)
	if err != nil {
		o.ConnzErr = err
		return o, evidence
	}
	stop()
	o.Server, err = netip.ParseAddrPort(endpoint)
	if err != nil {
		o.ConnzErr = err
		return o, evidence
	}
	_, stop, err = s.nativeHost.Reach(ctx, finding.Pod, writerhold.MonitorPort)
	if err != nil {
		o.ConnzErr = err
		return o, evidence
	}
	stop()
	varz, err := s.readServerVarz(ctx, server)
	if err != nil {
		o.ConnzErr = fmt.Errorf("read report server's live varz: %w", err)
		return o, evidence
	}
	if varz.ServerID != finding.ServerID || varz.ServerName != finding.ServerName {
		o.ConnzErr = fmt.Errorf("report server's live varz does not match the finding")
		return o, evidence
	}
	evidence["server_varz"] = varz
	o.Connz, o.ConnzErr = s.readServerConnz(ctx, server)
	if o.ConnzErr != nil {
		return o, evidence
	}
	unaware, unawareErr := fixture.unaware.proc.ReadTCP(ctx, fixture.unaware.id, o.Server)
	aware, awareErr := fixture.aware.proc.ReadTCP(ctx, fixture.aware.id, o.Server)
	o.Unaware.After, o.Unaware.Err = unaware.After, unawareErr
	o.Aware.After, o.Aware.Err = aware.After, awareErr
	o.Unaware.Sockets, o.Aware.Sockets = unaware.Sockets, aware.Sockets
	// Recheck the server's own listeners after the HTTP and socket reads too.
	for _, port := range []int{writerhold.ClientPort, writerhold.MonitorPort} {
		_, stop, err := s.nativeHost.Reach(ctx, finding.Pod, port)
		if err != nil {
			o.ConnzErr = err
			return o, evidence
		}
		stop()
	}
	after := s.readHoldStatus(ctx, before.HoldID)
	evidence["row_after"] = after
	if after.ExitCode == 0 && after.Phase == "held" && after.Gen == before.Gen && after.HoldID == before.HoldID {
		o.ConnzPhase = "held"
	} else {
		o.ConnzErr = fmt.Errorf("report binding row changed or could not be read after observation")
	}
	return o, evidence
}

func reportOwnershipEvidence(o reportSocketOwnership) map[string]any {
	evidence := map[string]any{"expected": o.Expected, "before": o.Before, "after": o.After, "sockets": o.Sockets}
	if o.Err != nil {
		evidence["error"] = o.Err.Error()
	}
	return evidence
}
