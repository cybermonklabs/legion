package dispatchlauncher

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
)

// WriteOptions supplies the launcher's saved directory, the Dispatch transport and the clock.
// The caller resolves the launcher identity and checks it against the active session.
// Output receives the notice when the request is saved and still unconfirmed.
type WriteOptions struct {
	SocketPath  string
	SavedDir    string
	DispatchURL string
	Doer        Doer
	Clock       Clock
	DryRun      bool
	Output      io.Writer

	afterSync func(*os.File)
}

func saveFailure(code, detail string) error { return &Error{Code: code, Detail: detail} }
func saveUsage(code, detail string) error   { return &Error{Code: code, Detail: detail, exit: 2} }

func saveUUIDKey(now time.Time) string {
	key := uuid.New()
	millis := uint64(now.UnixMilli())
	binary.BigEndian.PutUint16(key[:2], uint16(millis>>32))
	binary.BigEndian.PutUint32(key[2:6], uint32(millis))
	key[6] = key[6]&0x0f | 0x70
	return key.String()
}

func saveReadRegular(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > launcherwire.SavedRequestBytes {
		return nil, fmt.Errorf("invalid saved file %s", path)
	}
	return io.ReadAll(io.LimitReader(file, launcherwire.SavedRequestBytes+1))
}

func saveNextNumber(dir string) (uint64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var number uint64
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || name == launcherwire.TaskFile || !strings.HasSuffix(name, launcherwire.SavedRequestSuffix) || strings.HasSuffix(name, launcherwire.SavedAnswerSuffix) {
			continue
		}
		data, err := saveReadRegular(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		request, err := launcherwire.DecodeSavedRequest(data)
		if err != nil {
			continue
		}
		switch v := request.(type) {
		case launcherwire.SavedReport:
			if name == v.Key+launcherwire.SavedRequestSuffix {
				number = max(number, v.Number)
			}
		case launcherwire.SavedWait:
			if name == v.Key+launcherwire.SavedRequestSuffix {
				number = max(number, v.Number)
			}
		}
	}
	if number == math.MaxUint64 {
		return 0, errors.New("saved request number would overflow")
	}
	return number + 1, nil
}

func saveRequest(opts WriteOptions, key string, request launcherwire.SavedRequest) error {
	data, err := json.Marshal(request)
	if err != nil {
		return saveFailure("SAVE_REQUEST", fmt.Sprintf("encode saved request: %v", err))
	}
	if len(data) > launcherwire.SavedRequestBytes {
		return saveFailure("SAVED_REQUEST_TOO_LARGE", fmt.Sprintf("saved request is %d bytes, which exceeds the %d byte limit", len(data), launcherwire.SavedRequestBytes))
	}
	if err := saveAtomic(opts, key+launcherwire.SavedRequestSuffix, data); err != nil {
		return saveFailure("SAVE_REQUEST", fmt.Sprintf("save request %s: %v", key, err))
	}
	return nil
}

func saveAtomic(opts WriteOptions, name string, data []byte) error {
	dir, err := os.Open(opts.SavedDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	file, err := os.CreateTemp(opts.SavedDir, ".request-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := errors.Join(saveSync(file, opts.afterSync), file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), filepath.Join(opts.SavedDir, name)); err != nil {
		return err
	}
	return saveSync(dir, opts.afterSync)
}

func saveSync(file *os.File, observe func(*os.File)) error {
	if err := file.Sync(); err != nil {
		return err
	}
	if observe != nil {
		observe(file)
	}
	return nil
}

func saveFinish(ctx context.Context, opts WriteOptions, request launcherwire.SavedRequest) (SendResult, error) {
	result, err := SendSaved(ctx, opts.Doer, opts.Clock, opts.DispatchURL, request, false)
	if err != nil {
		return result, err
	}
	if result.State == SendPending {
		savePrintPending(opts.Output, result.Key, result.Detail)
		return result, nil
	}
	data, err := json.Marshal(result.Answer)
	if err == nil {
		err = saveAtomic(opts, result.Key+launcherwire.SavedAnswerSuffix, data)
	}
	if result.State == SendRefused {
		return result, saveFailure(result.Code, result.Detail)
	}
	if err != nil && opts.Output != nil {
		fmt.Fprintf(opts.Output, "Dispatch confirmed request %s. The answer file could not be saved.\n", result.Key)
	}
	return result, nil
}

func savePrintPending(out io.Writer, key, why string) {
	if out != nil {
		fmt.Fprintf(out, "Request %s is unconfirmed: %s. The request is saved. You can end the turn.\n", key, why)
	}
}

func saveDeadline(ctx context.Context, clock Clock, budget time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	deadline := clock.After(budget)
	go func() {
		select {
		case <-deadline:
			cancel(context.DeadlineExceeded)
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(context.Canceled) }
}
