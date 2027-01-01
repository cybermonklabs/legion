package main

import "testing"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MAX_DOC_CONNECTIONS": documentConnectionCapReachesTheService,
})
