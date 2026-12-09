#!/usr/bin/env python3
from mutation import main

CHANGES = [
    ('packages/daemon/internal/daemon/outbox.go', '\tif errors.As(err, &stream) {\n\t\tr.log.Error(streamRefused, append(fields, "status", http.StatusConflict, "code", listenerwire.CodeStreamRefused, "refusal", stream.Message)...)\n\t\treturn true\n\t}', '\tif errors.As(err, &stream) {\n\t\treturn false\n\t}'),
    ('packages/daemon/internal/daemon/outbox.go', '\t"github.com/sjawhar/envoy/listenerwire"\n\t"github.com/sjawhar/envoy/steprecord"\n', '\t"github.com/sjawhar/envoy/steprecord"\n'),
]

if __name__ == "__main__":
    main(CHANGES)
