//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var codec = leanlink.NewTheorems("../lean", "Cores.Codec",
	"Codec.decode_encode", "Codec.getCount_putCount", "Codec.getU64_putU64", "Codec.getList_put",
	"Codec.int64_get_put", "Codec.bool_get_put", "Codec.string_get_put", "Codec.list_get_put",
	"Codec.open_get_put", "Codec.close_get_put", "Codec.moot_get_put",
)

func TestLean_decode_encode(t *testing.T)     { codec.Check(t, "Codec.decode_encode") }
func TestLean_getCount_putCount(t *testing.T) { codec.Check(t, "Codec.getCount_putCount") }
func TestLean_getU64_putU64(t *testing.T)     { codec.Check(t, "Codec.getU64_putU64") }
func TestLean_getList_put(t *testing.T)       { codec.Check(t, "Codec.getList_put") }
func TestLean_int64_get_put(t *testing.T)     { codec.Check(t, "Codec.int64_get_put") }
func TestLean_bool_get_put(t *testing.T)      { codec.Check(t, "Codec.bool_get_put") }
func TestLean_string_get_put(t *testing.T)    { codec.Check(t, "Codec.string_get_put") }
func TestLean_list_get_put(t *testing.T)      { codec.Check(t, "Codec.list_get_put") }
func TestLean_open_get_put(t *testing.T)      { codec.Check(t, "Codec.open_get_put") }
func TestLean_close_get_put(t *testing.T)     { codec.Check(t, "Codec.close_get_put") }
func TestLean_moot_get_put(t *testing.T)      { codec.Check(t, "Codec.moot_get_put") }

var subjects = leanlink.NewTheorems("../lean", "Cores.Core", "Core.workflowNoticeSubject_slash_collision")

func TestLean_workflowNoticeSubject_slash_collision(t *testing.T) {
	subjects.Check(t, "Core.workflowNoticeSubject_slash_collision")
}
