#!/usr/bin/env python3
"""Accept a forward's provenance from its dedupe-key root alone, as before the event-root repair.

A role-lane forward of a key that names no upstream event is stored under its event-id root
(roleForward.msgID). Without that root, recovery keeps the routing prefix, double-prefixes the
replacement's key and cannot accept a forward past the original stored under the single key.
"""
from mutation import main

CHANGES = [(
    'packages/envoy/cmd/listener/role_withdrawal_index.go',
    '\tfor _, root := range [...]string{bus.ForwardMsgID(item.DedupeKey, original.stored.Subject), bus.ForwardMsgID(item.EventID, original.stored.Subject)} {\n',
    '\tfor _, root := range [...]string{bus.ForwardMsgID(item.DedupeKey, original.stored.Subject)} {\n',
)]

if __name__ == '__main__':
    main(CHANGES)
