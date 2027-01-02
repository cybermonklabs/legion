package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
)

const sessionsImportUsage = "usage: legion sessions import --dsn-file <file> --claims <file|-> [--tree <KEY>] [--tree-volume <dir>]"

func newSessionsImportCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "import --dsn-file <file> --claims <file|->",
		Short: "copy every recorded session file of a claims list into the session database",
	}
	input := addSessionsInput(cmd.Flags())
	tree := cmd.Flags().String("tree", "", "copy the sessions of this tree's claims alone")
	treeVolume := cmd.Flags().String("tree-volume", "", "read each session from the tree volume mounted here rather than at its recorded path")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, args []string) int {
		return runSessionsImport(ctx, input, *tree, *treeVolume, args, stdout, stderr)
	})
	return cmd
}

type sessionsInput struct {
	dsnFile, claimsFile *string
}

func addSessionsInput(flags *pflag.FlagSet) sessionsInput {
	return sessionsInput{
		dsnFile:    flags.String("dsn-file", "", "file holding the session database's postgres:// URL (required)"),
		claimsFile: flags.String("claims", "", "the claims `legion claims list --json` printed, or - for stdin (required)"),
	}
}

func (in sessionsInput) open(ctx context.Context, args []string, stderr io.Writer) (claims []importedClaim, conn *ompsessions.Conn, code int) {
	if len(args) != 0 {
		fmt.Fprintf(stderr, "legion sessions import: unexpected argument %q\n%s\n", args[0], sessionsImportUsage)
		return nil, nil, 2
	}
	for _, pair := range [][2]string{{"dsn-file", *in.dsnFile}, {"claims", *in.claimsFile}} {
		if pair[1] == "" {
			fmt.Fprintf(stderr, "legion sessions import: --%s is required\n%s\n", pair[0], sessionsImportUsage)
			return nil, nil, 2
		}
	}
	claims, err := readImportedClaims(*in.claimsFile)
	if err != nil {
		fmt.Fprintf(stderr, "legion sessions import: %v\n", err)
		return nil, nil, 1
	}
	conn, err = ompsessions.Connect(ctx, *in.dsnFile)
	if err != nil {
		fmt.Fprintf(stderr, "legion sessions import: %v\n", err)
		return nil, nil, 1
	}
	return claims, conn, 0
}

type importedClaim struct {
	Token       string `json:"token"`
	Tree        string `json:"tree"`
	Session     string `json:"session"`
	SessionFile string `json:"sessionFile"`
}

func runSessionsImport(ctx context.Context, input sessionsInput, tree, treeVolume string, args []string, stdout, stderr io.Writer) int {
	claims, conn, code := input.open(ctx, args, stderr)
	if conn == nil {
		return code
	}
	defer conn.Close(context.Background())

	selected := func(c importedClaim) bool { return tree == "" || c.Tree == tree }
	counts := map[string]int{}
	matched := 0
	for _, c := range claims {
		if !selected(c) {
			continue
		}
		matched++
		outcome, file, err := importClaimSession(ctx, conn, c, treeVolume)
		if file == "" {
			fmt.Fprintf(stdout, "%s recorded no session: nothing to copy\n", c.Token)
			counts["nothing recorded"]++
			continue
		}
		var conflict *ompsessions.ConflictError
		var ambiguous *sessionFileAmbiguityError
		switch {
		case errors.As(err, &conflict), errors.As(err, &ambiguous):
			fmt.Fprintf(stdout, "%s refused %s: %v\n", c.Token, file, err)
			counts["refused"]++
		case err != nil:
			fmt.Fprintf(stdout, "%s failed %s: %v\n", c.Token, file, err)
			counts["failed"]++
		case outcome.Outcome == ompsessions.Copied:
			fmt.Fprintf(stdout, "%s copied %s (%s)\n", c.Token, file, outcome.Summary)
			counts["copied"]++
		default:
			fmt.Fprintf(stdout, "%s copied before %s (identical, %s)\n", c.Token, file, outcome.Summary)
			counts["copied before"]++
		}
	}

	if matched == 0 && tree != "" {
		fmt.Fprintf(stderr, "legion sessions import: the claims list %s has no claim of %s\n", *input.claimsFile, tree)
		return 1
	}
	missing, err := missingSessions(ctx, conn, claims)
	if err != nil {
		fmt.Fprintf(stderr, "legion sessions import: %v\n", err)
		return 1
	}
	missingHere := 0
	for _, c := range missing {
		fmt.Fprintf(stdout, "%s missing %s: the session table holds no such session (tree %s)\n", c.Token, c.SessionFile, c.Tree)
		if selected(c) {
			missingHere++
		}
	}
	counts["missing"] = len(missing)
	var summary []string
	for _, outcome := range []string{"copied", "copied before", "nothing recorded", "failed", "refused", "missing"} {
		summary = append(summary, fmt.Sprintf("%s %d", outcome, counts[outcome]))
	}
	fmt.Fprintf(stdout, "legion sessions import: %s\n", strings.Join(summary, ", "))
	if counts["failed"] > 0 || counts["refused"] > 0 || missingHere > 0 {
		return 1
	}
	return 0
}

// sessionsSubPath is the directory of a tree volume that holds its roles' Oh My Pi sessions, and
// ompSessionsDir is where a role's Oh My Pi keeps them, the path each claim records.
const (
	sessionsSubPath = "sessions"
	ompSessionsDir  = launcher.Home + "/.omp/profiles/legion/agent/sessions"
)

// sessionOnVolume is where the recorded session file is on a tree volume mounted at root.
func sessionOnVolume(file, root string) (string, error) {
	rest, ok := strings.CutPrefix(file, ompSessionsDir+"/")
	if !ok || rest == "" || filepath.Clean(rest) != rest || strings.HasPrefix(rest, "../") {
		return "", fmt.Errorf("recorded OMP session file %s is not under %s, the only directory a role keeps sessions in; it names no place on a tree volume",
			file, ompSessionsDir)
	}
	return filepath.Join(root, sessionsSubPath, rest), nil
}

// sessionFromVolume is the recorded path of a session file found on a tree volume mounted at root.
func sessionFromVolume(file, root string) (string, error) {
	sessions := filepath.Join(root, sessionsSubPath)
	relative, err := filepath.Rel(sessions, filepath.Clean(file))
	if err != nil || relative == "." || !filepath.IsLocal(relative) {
		return "", fmt.Errorf("session file %s is not under %s", file, sessions)
	}
	return filepath.Join(ompSessionsDir, relative), nil
}

type sessionFileAmbiguityError struct {
	session string
	files   []string
}

func (e *sessionFileAmbiguityError) Error() string {
	return fmt.Sprintf("session %s has multiple files: %s", e.session, strings.Join(e.files, ", "))
}

func importClaimSession(ctx context.Context, conn *ompsessions.Conn, c importedClaim, treeVolume string) (importedSession, string, error) {
	if c.SessionFile != "" {
		outcome, err := importSession(ctx, conn, c.SessionFile, treeVolume)
		return outcome, c.SessionFile, err
	}
	if c.Session == "" {
		return importedSession{}, "", nil
	}
	volume := treeVolume
	if volume == "" {
		volume = rolestart.TreeRoot
	}
	source, err := sessionFileForID(c.Session, volume)
	if err != nil {
		return importedSession{}, "session " + c.Session, err
	}
	outcome, err := importSession(ctx, conn, source, volume)
	return outcome, source, err
}

func sessionFileForID(session, treeVolume string) (string, error) {
	if !claudelaunch.IsSessionID(session) {
		return "", fmt.Errorf("recorded session %q is not a UUID", session)
	}
	root := treeVolume
	if root == "" {
		root = rolestart.TreeRoot
	}
	sessions := filepath.Join(root, sessionsSubPath)
	suffix := "_" + session + ".jsonl"
	var files []string
	folders, _ := os.ReadDir(sessions)
	for _, folder := range folders {
		dir := filepath.Join(sessions, folder.Name())
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if name := entry.Name(); strings.HasSuffix(name, suffix) {
				files = append(files, filepath.Join(dir, name))
			}
		}
	}
	switch len(files) {
	case 0:
		return "", fmt.Errorf("recorded session %s was not found under %s", session, sessions)
	case 1:
		return sessionFromVolume(files[0], root)
	default:
		return "", &sessionFileAmbiguityError{session: session, files: files}
	}
}

func missingSessions(ctx context.Context, conn *ompsessions.Conn, claims []importedClaim) ([]importedClaim, error) {
	var missing []importedClaim
	for _, c := range claims {
		if c.SessionFile == "" {
			continue
		}
		_, found, err := ompsessions.Written(ctx, conn, c.SessionFile)
		if err != nil {
			return nil, err
		}
		if !found {
			missing = append(missing, c)
		}
	}
	return missing, nil
}

func readImportedClaims(file string) ([]importedClaim, error) {
	var body []byte
	var err error
	if file == "-" {
		body, err = io.ReadAll(os.Stdin)
	} else {
		body, err = os.ReadFile(file)
	}
	if err != nil {
		return nil, fmt.Errorf("read the claims list %s: %w", file, err)
	}
	var list struct {
		Claims *[]importedClaim `json:"claims"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("the claims list %s is not what `legion claims list --json` prints: %w", file, err)
	}
	if list.Claims == nil {
		return nil, fmt.Errorf("the claims list %s has no claims member, which `legion claims list --json` prints", file)
	}
	claims := *list.Claims
	slices.SortFunc(claims, func(a, b importedClaim) int { return strings.Compare(a.Token, b.Token) })
	return claims, nil
}

type importedSession struct {
	Outcome ompsessions.Outcome
	Summary ompsessions.Summary
}

func importSession(ctx context.Context, conn *ompsessions.Conn, file, treeVolume string) (importedSession, error) {
	source, root := file, ""
	if treeVolume != "" {
		onVolume, err := sessionOnVolume(file, treeVolume)
		if err != nil {
			return importedSession{}, err
		}
		source = onVolume
		root = treeVolume
	}
	content, info, err := readSessionFile(source, root)
	if err != nil {
		return importedSession{}, fmt.Errorf("read the session file: %w", err)
	}
	outcome, err := ompsessions.Import(ctx, conn, file, content, info.ModTime())
	if err != nil {
		return importedSession{}, err
	}
	return importedSession{Outcome: outcome, Summary: ompsessions.Summarize(content)}, nil
}

func ignoringEINTR(fn func() error) error {
	for {
		err := fn()
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func openNoFollow(parent int, name string) (int, error) {
	var fd int
	err := ignoringEINTR(func() error {
		var err error
		fd, err = unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		return err
	})
	return fd, err
}

func openSessionFileBeneath(volume, relative string) (*os.File, error) {
	sessions := filepath.Join(volume, sessionsSubPath)
	if !filepath.IsLocal(relative) {
		return nil, fmt.Errorf("%s is not under the sessions directory %s", filepath.Join(sessions, relative), sessions)
	}
	if relative == "." {
		return nil, fmt.Errorf("%s is the sessions directory itself, not a session file", sessions)
	}
	var parent int
	if err := ignoringEINTR(func() error {
		var err error
		parent, err = unix.Open(volume, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		return err
	}); err != nil {
		return nil, fmt.Errorf("the tree volume %s cannot be opened: %w", volume, err)
	}
	components := append(strings.Split(sessionsSubPath, string(filepath.Separator)), strings.Split(relative, string(filepath.Separator))...)
	walked := volume
	for _, name := range components[:len(components)-1] {
		walked = filepath.Join(walked, name)
		directory, err := rolefile.OpenAncestor(parent, name, walked, 0)
		unix.Close(parent)
		if err != nil {
			switch {
			case errors.Is(err, unix.ELOOP):
				return nil, fmt.Errorf("%s is a symbolic link", walked)
			case errors.Is(err, unix.ENOENT):
				return nil, fmt.Errorf("%s is not on the tree volume", walked)
			case errors.Is(err, unix.ENOTDIR):
				return nil, fmt.Errorf("%s is not a directory", walked)
			}
			return nil, fmt.Errorf("%s cannot be opened: %w", walked, err)
		}
		parent = directory
	}
	leaf := components[len(components)-1]
	path := filepath.Join(walked, leaf)
	file, err := openNoFollow(parent, leaf)
	unix.Close(parent)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return nil, fmt.Errorf("%s is a symbolic link", path)
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return os.NewFile(uintptr(file), path), nil
}

func readSessionFile(source, root string) ([]byte, os.FileInfo, error) {
	var (
		opened *os.File
		err    error
	)
	if root == "" {
		opened, err = os.OpenFile(source, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, errors.New("refuses a symbolic link")
		}
	} else {
		sessions := filepath.Join(root, sessionsSubPath)
		var relative string
		relative, err = filepath.Rel(sessions, source)
		if err != nil {
			return nil, nil, fmt.Errorf("%s is not under the sessions directory %s", source, sessions)
		}
		opened, err = openSessionFileBeneath(root, relative)
	}
	if err != nil {
		return nil, nil, err
	}
	defer opened.Close()
	info, err := opened.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.New("is not a regular file")
	}
	content, err := io.ReadAll(opened)
	if err != nil {
		return nil, nil, err
	}
	return content, info, nil
}
