package testnats

import "github.com/sjawhar/envoy/testport"

// loopbackPorts is replaceable so a test can take a probed port before Docker binds it
// and check the refused-publish retry (TestAStartRetriedAfterARefusedPublishEnforcesItsUsers).
var loopbackPorts = testport.LoopbackPorts
