#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-shared/src/phase-reminder.ts', '  if (status < 400 || status >= 500 || status === 408 || status === 429) return undefined;', '  if (status < 600) return undefined;')]

if __name__ == "__main__":
    main(CHANGES)
