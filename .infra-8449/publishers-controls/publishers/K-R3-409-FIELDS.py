#!/usr/bin/env python3
from mutation import main

CHANGES = [
    ('packages/daemon/internal/daemon/outbox.go', 'r.log.Error(streamRefused, append(fields, "status", http.StatusConflict, "code", listenerwire.CodeStreamRefused, "refusal", stream.Message)...)', 'r.log.Error(streamRefused, append(fields, "refusal", stream.Message)...)'),
    ('packages/daemon/internal/daemon/outbox.go', '\t"github.com/sjawhar/envoy/listenerwire"\n\t"github.com/sjawhar/envoy/steprecord"\n', '\t"github.com/sjawhar/envoy/steprecord"\n'),
]

if __name__ == "__main__":
    main(CHANGES)
