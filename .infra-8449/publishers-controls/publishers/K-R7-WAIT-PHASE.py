#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-shared/src/phase-reminder.ts', '      const waitMs = error instanceof EnvoyApiError ? error.retryAfterMs(repliedAt) : 0;\n', '      const waitMs = error instanceof EnvoyApiError ? 0 : 0;\n')]

if __name__ == "__main__":
    main(CHANGES)
