#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-shared/src/phase-reminder.ts', '  if (status < 400 || status >= 500 || status === 408 || status === 429) return undefined;\n', '  if (status === 429 && error.reason !== "sender_rate_limited") return { status, code: error.code ?? error.reason };\n  if (status < 400 || status >= 500 || status === 408 || status === 429) return undefined;\n')]

if __name__ == "__main__":
    main(CHANGES)
