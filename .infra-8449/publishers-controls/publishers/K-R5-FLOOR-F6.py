#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/daemon/outbox.go', '\tvar bounded boundedRoleRetry\n\tif errors.As(cause, &bounded) && bounded.at.After(now) &&\n\t\t(retry.EvaluateAt == nil || bounded.at.Before(*retry.EvaluateAt)) {\n\t\tretry.EvaluateAt = &bounded.at\n\t}', '\tvar bounded boundedRoleRetry\n\tif false && errors.As(cause, &bounded) && bounded.at.After(now) {\n\t\tretry.EvaluateAt = &bounded.at\n\t}')]

if __name__ == "__main__":
    main(CHANGES)
