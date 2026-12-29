package census

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/natsversion"
)

func evaluate(reading Reading, dropKinds, dropUsers []string, holdListing *natsversion.HubRule) *Reason {
	refuse := func(code ReasonCode, message string) *Reason { return &Reason{Code: code, Message: message} }
	started, err := utc(reading.StartedAt)
	if err != nil {
		return refuse(ReasonCensusOutput, "census startedAt is invalid")
	}
	finished, err := utc(reading.FinishedAt)
	if err != nil || finished.Before(started) {
		return refuse(ReasonCensusOutput, "census finishedAt is invalid")
	}
	lookback, ok := lookbackOf(reading.GuardLookbackNanos)
	if !ok {
		return refuse(ReasonCensusOutput, "census guardLookbackNanos is missing or outside the fifteen-minute bound")
	}
	if len(reading.Servers) == 0 {
		return refuse(ReasonServerMissing, "census has no declared server observations")
	}
	names, ids := map[string]bool{}, map[string]bool{}
	for _, server := range reading.Servers {
		if server.Name == "" || names[server.Name] {
			return refuse(ReasonCensusOutput, "census repeats or omits a server name")
		}
		names[server.Name] = true
		if server.VarzBefore == nil || server.VarzAfter == nil {
			return refuse(ReasonServerMissing, fmt.Sprintf("server %s has no complete varz observations", server.Name))
		}
		if server.ID == "" || ids[server.ID] {
			return refuse(ReasonCensusOutput, fmt.Sprintf("server %s has no unique server identity", server.Name))
		}
		ids[server.ID] = true
		before, after := server.VarzBefore, server.VarzAfter
		now, err := utc(after.Now)
		if err != nil {
			return refuse(ReasonCensusOutput, fmt.Sprintf("server %s has an invalid server clock", server.Name))
		}
		beforeNow, err := utc(before.Now)
		if err != nil || beforeNow.After(now) {
			return refuse(ReasonServerRecentChange, fmt.Sprintf("server %s changed its clock during collection", server.Name))
		}
		start, err := utc(after.Start)
		if err != nil {
			return refuse(ReasonCensusOutput, fmt.Sprintf("server %s has an invalid start time", server.Name))
		}
		load, err := utc(after.ConfigLoadTime)
		if err != nil {
			return refuse(ReasonCensusOutput, fmt.Sprintf("server %s has an invalid reload time", server.Name))
		}
		if _, err := utc(before.Start); err != nil {
			return refuse(ReasonCensusOutput, fmt.Sprintf("server %s has an invalid initial start time", server.Name))
		}
		if _, err := utc(before.ConfigLoadTime); err != nil {
			return refuse(ReasonCensusOutput, fmt.Sprintf("server %s has an invalid initial reload time", server.Name))
		}
		if before.Start != after.Start || before.ConfigLoadTime != after.ConfigLoadTime || before.ConfigDigest != after.ConfigDigest || before.Version != after.Version || before.GitCommit != after.GitCommit {
			return refuse(ReasonServerRecentChange, fmt.Sprintf("server %s changed identity, configuration or build during collection", server.Name))
		}
		cutoff := now.Add(-lookback - time.Minute)
		if !start.Before(cutoff) || !load.Before(cutoff) {
			return refuse(ReasonServerRecentChange, fmt.Sprintf("server %s started or reloaded inside the guarded interval", server.Name))
		}
		if before.ConfigDigest == "" || after.ConfigDigest == "" {
			return refuse(ReasonCensusOutput, fmt.Sprintf("server %s has no configuration digest", server.Name))
		}
		if holdListing != nil && !holdListing.Carries(natsversion.HubBuild{Version: after.Version, GitCommit: after.GitCommit}, "fix-closed-client-teardown") {
			return refuse(ReasonServerBuild, fmt.Sprintf("server %s build %s at commit %s does not carry fix-closed-client-teardown", server.Name, after.Version, after.GitCommit))
		}
		since, err := utc(server.ClosedWindow.Since)
		if err != nil {
			return refuse(ReasonClosedWindow, fmt.Sprintf("server %s has an invalid closed-window marker", server.Name))
		}
		if server.ClosedWindow.Complete {
			if !since.Equal(start) {
				return refuse(ReasonClosedWindow, fmt.Sprintf("server %s complete closed window does not begin at server start", server.Name))
			}
		} else if !since.Before(cutoff) {
			return refuse(ReasonClosedWindow, fmt.Sprintf("server %s closed window overflows the guarded interval", server.Name))
		}
		if server.Connections == nil {
			return refuse(ReasonCensusOutput, fmt.Sprintf("server %s omits connection observations", server.Name))
		}
		cids := map[string]bool{}
		for _, connection := range server.Connections {
			if !decimal(connection.CID) || cids[connection.CID] {
				return refuse(ReasonCensusOutput, fmt.Sprintf("server %s has an invalid or repeated connection id", server.Name))
			}
			cids[connection.CID] = true
			if _, err := utc(connection.Start); err != nil {
				return refuse(ReasonCensusOutput, fmt.Sprintf("server %s connection %s has no valid start", server.Name, connection.CID))
			}
			var stop time.Time
			switch connection.State {
			case "open":
				if connection.Stop != "" {
					return refuse(ReasonCensusOutput, "open connection carries a stop time")
				}
			case "closed":
				stop, err = utc(connection.Stop)
				if err != nil || stop.After(now) {
					return refuse(ReasonCensusOutput, "closed connection carries an invalid stop time")
				}
			default:
				return refuse(ReasonCensusOutput, "connection state is neither open nor closed")
			}
			if !validIdentity(connection) {
				return refuse(ReasonCensusOutput, fmt.Sprintf("server %s connection %s has inconsistent authorized identity", server.Name, connection.CID))
			}
			matched := connection.Class == ClassAuthService && slices.Contains(dropKinds, connection.Kind) || connection.User != "" && slices.Contains(dropUsers, connection.User)
			if matched && (connection.State == "open" || !stop.Before(cutoff)) {
				return refuse(ReasonClosedRecent, fmt.Sprintf("server %s connection %s authorized as %s (kind=%s user=%s) is %s inside the guarded interval", server.Name, connection.CID, connection.AuthorizedUser, connection.Kind, connection.User, connection.State))
			}
		}
	}
	return nil
}
func endedClientsLost(reading Reading, rule natsversion.HubRule) *Reason {
	for _, server := range reading.Servers {
		if server.ClosedWindow.Complete {
			continue
		}
		now, _ := utc(server.VarzAfter.Now)
		since, _ := utc(server.ClosedWindow.Since)
		lookback := EndedClientLookback(rule, natsversion.HubBuild{Version: server.VarzAfter.Version, GitCommit: server.VarzAfter.GitCommit})
		if !since.Before(now.Add(-lookback)) {
			return &Reason{Code: ReasonClosedWindow, Message: fmt.Sprintf("server %s lists ended connections only since %s, and on its build a client can still publish for %s after its end", server.Name, server.ClosedWindow.Since, lookback)}
		}
	}
	return nil
}
func lookbackOf(value string) (time.Duration, bool) {
	if !decimal(value) {
		return 0, false
	}
	n, err := strconv.ParseInt(value, 10, 64)
	return time.Duration(n), err == nil && n >= 0 && time.Duration(n) <= readBound
}
func validIdentity(connection Connection) bool {
	if connection.Reason == "Authentication Failure" || connection.Reason == "Authentication Timeout" {
		return connection.State == "closed" && connection.Class == ClassNoUser && connection.Kind == "" && connection.User == ""
	}
	switch connection.Class {
	case ClassAuthService:
		kind, id, ok := strings.Cut(connection.AuthorizedUser, "/")
		return ok && kind != "" && id != "" && connection.Kind == kind && connection.User == "" && !strings.ContainsAny(kind, " \t\r\n")
	case ClassSessionUser, ClassStaticUser:
		if connection.Kind != "" || connection.AuthorizedUser == "" || connection.AuthorizedUser == "[REDACTED]" || sentinel(connection.User) {
			return false
		}
		if isNkey(connection.AuthorizedUser) {
			return connection.Class != ClassSessionUser || connection.User != ""
		}
		return connection.User == connection.AuthorizedUser
	case ClassNoUser:
		return connection.AuthorizedUser == "" && connection.Kind == "" && connection.User == ""
	default:
		return false
	}
}
func isNkey(user string) bool {
	if len(user) != 56 || user[0] != 'U' {
		return false
	}
	for _, c := range user {
		if !(c >= 'A' && c <= 'Z' || c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}
func sentinel(user string) bool {
	return user == "not in the hub's configuration" || user == "not an nkey of the hub's configuration"
}
func retainRecent(reading Reading) Reading {
	result := reading
	result.Servers = make([]ServerReading, len(reading.Servers))
	lookback, _ := lookbackOf(reading.GuardLookbackNanos)
	for i, server := range reading.Servers {
		result.Servers[i] = server
		result.Servers[i].Connections = make([]Connection, 0, len(server.Connections))
		now, _ := utc(server.VarzAfter.Now)
		cutoff := now.Add(-lookback - time.Minute)
		for _, connection := range server.Connections {
			stop, _ := utc(connection.Stop)
			if connection.State == "open" || !stop.Before(cutoff) {
				result.Servers[i].Connections = append(result.Servers[i].Connections, connection)
			}
		}
	}
	return result
}
