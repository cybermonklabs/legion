#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-legion/src/stall-teller.ts', '  if (!(error instanceof EnvoyApiError) || error.bodyReadFailed) return false;\n', '  if (!(error instanceof EnvoyApiError)) return false;\n')]

if __name__ == "__main__":
    main(CHANGES)
