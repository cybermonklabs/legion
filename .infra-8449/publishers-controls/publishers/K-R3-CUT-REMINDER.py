#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-shared/src/phase-reminder.ts', '  if (!(error instanceof EnvoyApiError) || error.bodyReadFailed) return undefined;\n', '  if (!(error instanceof EnvoyApiError)) return undefined;\n')]

if __name__ == "__main__":
    main(CHANGES)
