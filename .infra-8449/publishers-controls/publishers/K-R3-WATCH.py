#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/pi-legion/src/watched-workflows.ts', '`legion: ${line}. This session does not hear those runs yet;', '`legion: subscription of ${watched} was answered 503. This session does not hear those runs yet;')]

if __name__ == "__main__":
    main(CHANGES)
