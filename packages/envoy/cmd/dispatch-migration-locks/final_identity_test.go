package main

type finalIdentityCandidate struct {
	Key              incarnationKey
	ReadID           int
	ActivityRowIndex int
	Connection       uint64
	S0Sequence       uint64
	S1Sequence       uint64
	S0Offset         int64
	S1Offset         int64
	Connected        ownershipRecord
}

func finalIdentityCandidates(reads []qualifiedRead, run, child string) []finalIdentityCandidate {
	if run == "" || child == "" {
		return nil
	}
	var candidates []finalIdentityCandidate
	for _, read := range reads {
		if read.fixture || read.readID <= 0 || read.raw.Start.IsZero() || read.raw.End.Before(read.raw.Start) ||
			!finalIdentityBoundaryValid(read.ledgerStart) || !finalIdentityBoundaryValid(read.ledgerEnd) ||
			read.ledgerEnd.Sequence <= read.ledgerStart.Sequence || read.ledgerEnd.Offset <= read.ledgerStart.Offset {
			continue
		}
		for activityIndex, activity := range read.raw.Backends {
			var identity backendIdentity
			for _, before := range read.before.Backends {
				if before.PID == activity.PID {
					identity = before
					break
				}
			}
			if !finalIdentityCensusPresent(read.before, identity) || !finalIdentityCensusPresent(read.after, identity) {
				continue
			}
			key := incarnationKey{Run: run, Child: child, backendIdentity: identity}
			presence, present := read.incarnation[key]
			purpose, attributed := read.purpose[key]
			if !present || presence.state != resolvedPresent || presence.reason != reasonNone || presence.readID != read.readID ||
				!attributed || purpose != purposeUnknown || activity.BackendStart != nil && activity.BackendStart.UnixMicro() != identity.BackendStartMicros {
				continue
			}
			activityCount := 0
			for _, row := range read.raw.Backends {
				if row.PID == identity.PID {
					activityCount++
				}
			}
			if activityCount != 1 {
				continue
			}
			if _, registered := read.ledgerStart.Registry[key]; registered {
				continue
			}
			registration, registered := read.ledgerEnd.Registry[key]
			connected := registration.Connected
			if !registered || registration.Purpose != purposeApplying || registration.Connection != connected.Connection ||
				connected.Run != run || connected.Child != child || connected.Identity != identity || connected.Kind != "connected" ||
				connected.Purpose != purposeApplying || connected.Sequence <= read.ledgerStart.Sequence || connected.Sequence > read.ledgerEnd.Sequence ||
				validateOwnershipRecord(connected) != nil || connected.QueryEnded.Before(connected.QueryStarted) {
				continue
			}
			connectionConflict := false
			for _, original := range read.ledgerStart.Registry {
				if original.Connection == registration.Connection {
					connectionConflict = true
					break
				}
			}
			if !connectionConflict {
				for other, original := range read.ledgerEnd.Registry {
					if other != key && original.Connection == registration.Connection {
						connectionConflict = true
						break
					}
				}
			}
			if connectionConflict {
				continue
			}
			candidates = append(candidates, finalIdentityCandidate{Key: key, ReadID: read.readID, ActivityRowIndex: activityIndex,
				Connection: registration.Connection, S0Sequence: read.ledgerStart.Sequence, S1Sequence: read.ledgerEnd.Sequence,
				S0Offset: read.ledgerStart.Offset, S1Offset: read.ledgerEnd.Offset, Connected: connected})
		}
	}
	return candidates
}

func finalIdentityBoundaryValid(boundary ledgerBoundary) bool {
	if boundary.Pending || boundary.Size < 0 || boundary.Offset != boundary.Size {
		return false
	}
	if boundary.Sequence == 0 {
		return boundary.Offset == 0 && len(boundary.Registry) == 0
	}
	return boundary.Offset > 0
}

func finalIdentityCensusPresent(census identityCensus, identity backendIdentity) bool {
	if identity.ServerStartMicros <= 0 || identity.DatabaseOID == 0 || identity.PID <= 0 || identity.BackendStartMicros <= 0 ||
		census.ServerStartMicros != identity.ServerStartMicros || census.DatabaseOID != identity.DatabaseOID ||
		census.Start.IsZero() || census.End.Before(census.Start) {
		return false
	}
	count := 0
	for _, sampled := range census.Backends {
		if sampled.PID == identity.PID {
			if sampled != identity {
				return false
			}
			count++
		}
	}
	return count == 1
}

func matchingFinalIdentityCandidate(candidates []finalIdentityCandidate, key incarnationKey) bool {
	if key.Run == "" || key.Child == "" || key.ServerStartMicros <= 0 || key.DatabaseOID == 0 || key.PID <= 0 || key.BackendStartMicros <= 0 {
		return false
	}
	for _, candidate := range candidates {
		if candidate.Key == key {
			return true
		}
	}
	return false
}
