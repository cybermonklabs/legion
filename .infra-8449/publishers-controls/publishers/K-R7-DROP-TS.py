#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/envoy-client/src/transport.ts', '                credential.stale(options.actingSession, outcome.presented) === true;\n', '                false;\n')]

if __name__ == "__main__":
    main(CHANGES)
