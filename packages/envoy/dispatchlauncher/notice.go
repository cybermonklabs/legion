package dispatchlauncher

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
)

func noticeWait(ctx context.Context, opts WriteOptions, key string) error {
	ctx, cancel := saveDeadline(ctx, opts.Clock, 5*time.Second)
	defer cancel()
	req := launcherwire.DeclareWaitRequest{ID: saveUUIDKey(), Key: key}
	line, err := noticeAsk(ctx, opts.SocketPath, req)
	if err != nil || len(line) == 0 {
		return err
	}
	answer, err := launcherwire.DecodeDeclareWaitAnswer(line)
	if err != nil {
		return noticeMalformed()
	}
	switch answer := answer.(type) {
	case launcherwire.WaitSaved:
		if answer.ID == req.ID {
			return nil
		}
	case launcherwire.WaitRefused:
		if answer.ID == req.ID {
			return saveFailure("LAUNCHER_WAIT_REFUSED", "launcher could not read the saved wait (not-readable)")
		}
	case launcherwire.VersionRefused:
		if answer.ID == req.ID {
			return saveFailure("LAUNCHER_VERSION_REFUSED", "launcher refused the notice protocol version")
		}
	}
	return noticeMalformed()
}

func noticeAsk(ctx context.Context, path string, req launcherwire.DeclareWaitRequest) ([]byte, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, nil
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return nil, nil
	}
	line, err := bufio.NewReader(conn).ReadSlice('\n')
	if err == nil {
		return line, nil
	}
	if errors.Is(context.Cause(ctx), context.DeadlineExceeded) || len(line) == 0 {
		return nil, nil
	}
	return nil, noticeMalformed()
}

func noticeMalformed() error {
	return saveFailure("LAUNCHER_MALFORMED_ANSWER", "launcher returned a malformed declare-wait answer")
}
