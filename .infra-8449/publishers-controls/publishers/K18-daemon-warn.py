#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/outbox.go', 'r.log.Error(streamRefused, append(fields, "status", http.StatusConflict, "code", listenerwire.CodeStreamRefused, "refusal", stream.Message)...)', 'r.log.Warn(streamRefused, append(fields, "status", http.StatusConflict, "code", listenerwire.CodeStreamRefused, "refusal", stream.Message)...)')]

if __name__ == "__main__":
    main(CHANGES)
