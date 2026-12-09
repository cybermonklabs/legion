#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-legion/src/stall-teller.ts', '        error instanceof EnvoyApiError && error.details.status === 429\n          ? error.retryAfterMs(deps.now())\n          : 0;', '        error instanceof EnvoyApiError && error.details.status === 429 && error.reason === "sender_rate_limited" && error.retryAfterSeconds !== undefined\n          ? error.retryAfterSeconds * 1_000\n          : 0;')]

if __name__ == "__main__":
    main(CHANGES)
