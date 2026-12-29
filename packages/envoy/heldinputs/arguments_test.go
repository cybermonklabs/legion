package heldinputs

import "testing"

func TestFixedArgumentsAreWholeArraysDerivedFromCurrentRows(t *testing.T) {
	copied, notCopied := true, false
	targets := []StoreTarget{{Name: "ENVOY_NOTIFICATIONS", Kind: "stream", Copied: &notCopied}, {Name: "KV_example", Kind: "bucket", Copied: &copied}, {Name: "KV_envoy_roles", Kind: "bucket", Copied: &copied}, {Name: "OBJ_archive", Kind: "object", Copied: &notCopied}}
	for _, args := range [][]string{{"streams", "update"}, {"streams", "update", "--retention-row", "KV_example"}, {"streams", "update", "--lanes", "notice,brokerwake"}, {"streams", "lower"}, {"streams", "session-age"}, {"hold", "recover"}, {"buckets", "restore", "--bucket", "example"}, {"buckets", "restore", "--empty", "--bucket", "example"}, {"buckets", "recreate", "--bucket", "envoy_roles"}} {
		op, err := MatchOperation("staging", args, targets, nil, "notice,brokerwake")
		if err != nil {
			t.Fatal(args, err)
		}
		if len(args) == 4 && args[2] == "--lanes" && op != StreamsUpdateLanes {
			t.Fatal("expected StreamsUpdateLanes, got", op)
		}
	}
	for _, args := range [][]string{{"streams", "lanes"}, {"streams", "update", "--retention-row", "ENVOY_NOTIFICATIONS"}, {"streams", "update", "--retention-row", "retired"}, {"streams", "update", "--lanes", "invented"}, {"streams", "update", "--address", "client=nats://hub"}, {"buckets", "restore", "example"}, {"buckets", "restore", "--bucket", "envoy_roles"}, {"buckets", "restore", "--bucket", "example", "--empty"}, {"buckets", "recreate", "--bucket", "example"}, {"store", "delete-capture"}} {
		if _, err := MatchOperation("staging", args, targets, nil, "notice,brokerwake"); err == nil {
			t.Fatal("unapproved whole array accepted", args)
		}
	}
	if _, err := MatchOperation("prod", []string{"buckets", "restore", "--bucket", "example"}, targets, nil, "notice,brokerwake"); err == nil {
		t.Fatal("production bucket restore admitted")
	}
	if _, err := MatchOperation("staging", []string{"streams", "update", "--lanes", "brokerwake,notice"}, targets, nil, "notice,brokerwake"); err == nil {
		t.Fatal("agent substituted a different whole committed operand")
	}
	targets[1].Copied = nil
	if _, err := ArgumentArrays("staging", targets, nil, ""); err == nil {
		t.Fatal("missing copied declaration treated as false")
	}
}
