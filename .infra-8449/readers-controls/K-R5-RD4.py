#!/usr/bin/env python3
"""Re-enter the legacy writer at newly added prompt-only acceptance hooks.

The replacement inlines the late/prompt dispatch the deleted roleFrameWithdrawn made: an
immediately-called closure that takes lateFrameWithdrawn for a frame stored late and
promptFrameWithdrawn otherwise, so the planted run builds and fails at its assertion.
"""
from mutation import main

CHANGES = [(
    'packages/envoy/cmd/listener/role_withdrawal_index.go',
    '\twithdrawn, err := promptFrameWithdrawn(ctx, cfg, original.frame, original.stored.Sequence, original.stored.Time, role)\n'
    '\tif err != nil || !withdrawn {\n'
    '\t\treturn original, false, err\n'
    '\t}\n',
    '\twithdrawn, err := func() (bool, error) {\n'
    '\t\tif frameStoredLate(original.frame, original.stored.Time) {\n'
    '\t\t\treturn lateFrameWithdrawn(ctx, cfg, original.frame, original.stored.Sequence, original.stored.Time, role)\n'
    '\t\t}\n'
    '\t\treturn promptFrameWithdrawn(ctx, cfg, original.frame, original.stored.Sequence, original.stored.Time, role)\n'
    '\t}()\n'
    '\tif err != nil || !withdrawn {\n'
    '\t\treturn original, false, err\n'
    '\t}\n',
)]

if __name__ == '__main__':
    main(CHANGES)
