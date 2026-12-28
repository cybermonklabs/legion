package api
import "testing"
func TestCrossLocks55(t *testing.T){for _,name:=range []string{"lock_order_no_cycle","cross_project_revocation","demotion_during_publication","revocation_during_publication"}{t.Run(name,func(t *testing.T){workerTLSAccessPublication(t,name)})}}
