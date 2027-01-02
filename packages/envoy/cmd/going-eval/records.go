package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func writeJSON(dir, name string, value any) error {
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err := temporary.Write(append(data, '\n')); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

func tryName(task string, try int) string {
	return filepath.Join("tries", task, strconv.Itoa(try)+".json")
}

type records map[string]map[int]tryRecord

func readRecords(out string) (records, error) {
	held := records{}
	root := filepath.Join(out, "tries")
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && path == root {
				return fs.SkipAll
			}
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".json") || strings.HasPrefix(entry.Name(), ".") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var record tryRecord
		if err := json.Unmarshal(data, &record); err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		if want := filepath.Join(out, tryName(record.Task, record.Try)); want != path {
			return fmt.Errorf("%s holds the try %s/%d, which belongs at %s", path, record.Task, record.Try, want)
		}
		if held[record.Task] == nil {
			held[record.Task] = map[int]tryRecord{}
		}
		held[record.Task][record.Try] = record
		return nil
	})
	return held, err
}

func (r records) lookup(task string, try int) (tryRecord, bool) {
	record, found := r[task][try]
	return record, found
}

type tryWork int

const (
	tryKept tryWork = iota
	tryRun
	tryJudge
)

func (r records) work(task string, try int) tryWork {
	record, found := r.lookup(task, try)
	switch {
	case !found || record.Error != "" || record.NotOnBuild != "" || record.CannotCheck != "":
		return tryRun
	case record.Unjudged != "":
		return tryJudge
	}
	return tryKept
}

type session struct {
	Started       time.Time `json:"started"`
	Ended         time.Time `json:"ended"`
	HighestMinute int       `json:"highest_minute_tokens"`
	Calls         int       `json:"calls"`
}

func appendSession(out string, s session) error {
	file, err := os.OpenFile(filepath.Join(out, "sessions.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	line, err := json.Marshal(s)
	if err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(append(line, '\n')); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

func readSessions(out string) ([]session, error) {
	data, err := os.ReadFile(filepath.Join(out, "sessions.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sessions []session
	for line := range strings.Lines(string(data)) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var s session
		if err := json.Unmarshal([]byte(line), &s); err != nil {
			return nil, fmt.Errorf("read sessions.jsonl: %w", err)
		}
		sessions = append(sessions, s)
	}
	return sessions, nil
}

type logFile struct {
	file   *os.File
	before *slog.Logger
	output io.Writer
	flags  int
}

func logTo(dir string) (io.Closer, error) {
	file, err := os.OpenFile(filepath.Join(dir, "runner.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	logs := &logFile{file: file, before: slog.Default(), output: log.Writer(), flags: log.Flags()}
	slog.SetDefault(slog.New(slog.NewTextHandler(file, nil)))
	return logs, nil
}

func (l *logFile) Close() error {
	slog.SetDefault(l.before)
	log.SetOutput(l.output)
	log.SetFlags(l.flags)
	return l.file.Close()
}
