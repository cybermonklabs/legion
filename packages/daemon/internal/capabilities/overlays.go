package capabilities

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/podsafety"
)

const overlaysVariable = "PI_CONFIG_FILES"

func OverlayEntries(value string) []string {
	return slices.DeleteFunc(strings.Split(value, ":"), func(entry string) bool { return entry == "" })
}

func CheckOverlays(ctx context.Context, img Image, overlays, own []string) (refused string, err error) {
	for _, file := range overlays {
		if err := podsafety.CheckOverlay(file); err != nil {
			return fmt.Sprintf("%s cannot be read: %v", file, err), nil
		}
	}
	run := func(list []string) (string, error) {
		const args = "config get retry.modelFallback --json"
		r := img.withOverlays(list).launch(ctx, args)
		switch {
		case r.err != nil:
			return "", fmt.Errorf("%s %s under PI_CONFIG_FILES %s: %w", img.shown(), args, strings.Join(list, ":"), r.err)
		case r.exit != 0:
			return errorLine(r), nil
		}
		return "", nil
	}
	var unanswered []error
	for _, file := range own {
		why, err := run([]string{file})
		if why != "" {
			return fmt.Sprintf("Oh My Pi refuses %s: %s", file, why), errors.Join(unanswered...)
		}
		if err != nil {
			unanswered = append(unanswered, err)
		}
	}
	why, err := run(overlays)
	if err != nil {
		unanswered = append(unanswered, err)
	}
	if why != "" {
		why = fmt.Sprintf("Oh My Pi refuses PI_CONFIG_FILES %s: %s", strings.Join(overlays, ":"), why)
	}
	return why, errors.Join(unanswered...)
}

type OverlayReads struct {
	values map[string]struct{}
	alone  map[string]struct{}
}

func (r *OverlayReads) Unread(value []string) (alone []string, unread bool) {
	if r.values == nil {
		r.values, r.alone = map[string]struct{}{}, map[string]struct{}{}
	}
	joined := strings.Join(value, ":")
	if _, read := r.values[joined]; read {
		return nil, false
	}
	r.values[joined] = struct{}{}
	alone = make([]string, 0, len(value))
	for _, file := range value {
		if _, read := r.alone[file]; read {
			continue
		}
		r.alone[file] = struct{}{}
		alone = append(alone, file)
	}
	return alone, true
}

func (img Image) withOverlays(list []string) Image {
	env := slices.DeleteFunc(slices.Clone(img.Env), func(pair string) bool { return strings.HasPrefix(pair, overlaysVariable+"=") })
	img.Env = append(env, overlaysVariable+"="+strings.Join(list, ":"))
	return img
}

func errorLine(r ran) string {
	lines := strings.Split(r.stderr+"\n"+r.stdout, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); strings.HasPrefix(line, "error:") {
			return oneLine(line)
		}
	}
	return r.failure()
}
