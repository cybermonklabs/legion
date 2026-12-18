package ciphertest

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
)

// RigBannerExports reads one snapshot of a rig's output through scripts/lib/rig-banner.sh.
// scripts names that library's scripts directory, work is the caller's private scratch,
// and banner is DEV_STACK_BANNER, DEV_BROKER_BANNER or DEV_AIRLOCK_BANNER.
// An incomplete block returns ready=false; a repeated opener returns an error.
// Unsupported values are omitted, and the last successfully decoded export of a name wins,
// as with rig_banner_read. Neither raw output nor decoded values enter errors or diagnostics.
func RigBannerExports(ctx context.Context, scripts, work, banner, text string) (values map[string]string, ready bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	log, err := os.CreateTemp(work, "rig-banner-*.log")
	if err != nil {
		return nil, false, errors.New("cannot create private rig banner snapshot")
	}
	defer os.Remove(log.Name())
	_, writeErr := log.WriteString(text)
	closeErr := log.Close()
	if writeErr != nil || closeErr != nil {
		return nil, false, errors.New("cannot write private rig banner snapshot")
	}
	// Only the library is sourced. The snapshot is data for its block selector and
	// decoder; NUL-framed name/value pairs carry the decoded bytes back to Go.
	const read = `. "$1/lib/rig-banner.sh" || exit
case "$2" in
  DEV_STACK_BANNER|DEV_BROKER_BANNER|DEV_AIRLOCK_BANNER) ;;
  *) exit 2 ;;
esac
markers="$2[@]"
set -- "$3" "${!markers}"
rig_banner_complete "$@" || exit 4
exports="$(rig_banner_exports "$@")" || exit
while IFS= read -r banner_line; do
  [ -n "$banner_line" ] || continue
  banner_name="${banner_line#  export }"
  banner_name="${banner_name%%=*}"
  if _rig_banner_decode "$1" "$banner_name" "${banner_line#*=}"; then
    printf '%s\0%s\0' "$banner_name" "$_rig_banner_banner_value"
  fi
done <<<"$exports"`
	cmd := exec.CommandContext(ctx, "bash", "--noprofile", "--norc", "-c", read, "rig-banner", scripts, banner, log.Name())
	cmd.Dir = work
	// In particular, no BASH_ENV, broker, cloud or Dispatch credential is inherited.
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=" + work, "TMPDIR=" + work}
	cmd.Stderr = io.Discard
	out, err := cmd.Output()
	if err != nil {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		var status *exec.ExitError
		if errors.As(err, &status) && status.ExitCode() == 4 {
			return nil, false, nil
		}
		return nil, false, errors.New("canonical rig banner reader failed or refused the banner")
	}
	values = make(map[string]string)
	fields := strings.Split(string(out), "\x00")
	if len(fields)%2 != 1 || fields[len(fields)-1] != "" {
		return nil, false, errors.New("canonical rig banner reader returned invalid framing")
	}
	for i := 0; i < len(fields)-1; i += 2 {
		values[fields[i]] = fields[i+1]
	}
	return values, true, nil
}
