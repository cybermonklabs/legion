#!/usr/bin/env bash
cd /legion/workspaces/cybermonklabs/legion/infra-10507.floor-drops/packages/envoy
go vet -tags testhooks ./internal/dispatch/store ./internal/dispatch/asof ./internal/dispatch/delivery ./internal/dispatch/api/tests/checks ./internal/dispatch/api/tests/issuestate ./internal/dispatch/api/tests/projects ./internal/dispatch/api/apitest/... && go vet -tags 'testhooks twobuild' ./cmd/dispatch
echo "vet exit $?"
