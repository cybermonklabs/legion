#!/usr/bin/env python3
from mutation import main

CHANGES = [('packages/daemon/internal/notify/notify.go', '\tif refused.Status == http.StatusUnauthorized && refused.Code == CodeBrokerTokenNotActive && refused.TokenInvalidated {\n', '\tif refused.Status == http.StatusUnauthorized && refused.Code == CodeBrokerTokenNotActive {\n')]

if __name__ == "__main__":
    main(CHANGES)
