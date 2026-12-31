package record

import (
	"math"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody"
)

// CheckNewNotice preserves rendered-source acceptance and checks the raw canonical request.
func CheckNewNotice(body, daemonSession string) error {
	if err := dispatchbody.Check(LongestPost(body)); err != nil {
		return err
	}
	_, err := dispatchbody.NoticeInput((MessagePost{Body: body}).RawPost(math.MaxInt64), daemonSession)
	return err
}
