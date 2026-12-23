package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReadSecretPointer(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "ENVOY_TOKEN")
	if err := os.WriteFile(good, []byte("  tok-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	blank := filepath.Join(dir, "BLANK")
	if err := os.WriteFile(blank, []byte(" \n\t"), 0o600); err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(dir, "ABSENT")

	secret, err := ReadSecretPointer("envoy_token_file", good)
	if err != nil {
		t.Fatalf("ReadSecretPointer: %v", err)
	}
	if secret != "tok-123" {
		t.Errorf("secret = %q, want the trimmed contents", secret)
	}

	if _, err := ReadSecretPointer("envoy_token_file", blank); err == nil ||
		err.Error() != "envoy_token_file names "+blank+", which is empty" {
		t.Errorf("blank file: err = %v", err)
	}

	_, err = ReadSecretPointer("operator_token_file", absent)
	if err == nil || err.Error() != "operator_token_file names a file that could not be read: it does not exist" || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("absent file: err = %v", err)
	}
}

func TestReadPrivateSecretPointer(t *testing.T) {
	dir := t.TempDir()
	write := func(name, contents string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := testexec.WriteFile(path, []byte(contents), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	good := write("owner-only", "  op-tok\n", 0o600)
	token, err := ReadPrivateSecretPointer("--operator-token-file", good)
	if err != nil || token != "op-tok" {
		t.Fatalf("ReadPrivateSecretPointer(0600) = %q, %v; want the trimmed token", token, err)
	}

	for _, tc := range []struct {
		name, path, want string
	}{
		{"group-readable", write("group", "op-tok\n", 0o640), "%s is readable by its group or others (mode 0640); chmod 0600 it"},
		{"other-readable", write("other", "op-tok\n", 0o604), "%s is readable by its group or others (mode 0604); chmod 0600 it"},
		{"blank", write("blank", " \n\t", 0o600), "names %s, which is empty"},
		{"absent", filepath.Join(dir, "absent"), "names a file that could not be read: it does not exist"},
		{"a directory", dir, "names %s, which is not a regular file"},
		{"a FIFO", fifo, "names %s, which is not a regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan error, 1)
			go func() {
				_, err := ReadPrivateSecretPointer("operator_token_file", tc.path)
				done <- err
			}()
			err := testwait.Receive(t, "ReadPrivateSecretPointer("+tc.path+")", done)
			want := "operator_token_file " + strings.Replace(tc.want, "%s", tc.path, 1)
			if err == nil || !strings.HasPrefix(err.Error(), want) {
				t.Fatalf("err = %v, want it to start %q", err, want)
			}
			if strings.Contains(err.Error(), "op-tok") {
				t.Fatalf("the refusal carries the token: %v", err)
			}
		})
	}
}

func TestReadGroupSecretPointer(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := testexec.WriteFile(path, []byte(" seed\n"), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o640); err != nil {
		t.Fatal(err)
	}
	refused := func(t *testing.T, path, want string) {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			_, err := ReadGroupSecretPointer("nats_nkey_seed_file", path)
			done <- err
		}()
		err := testwait.Receive(t, "ReadGroupSecretPointer("+path+")", done)
		if want := strings.Replace(want, "%s", path, 1); err == nil || err.Error() != want {
			t.Fatalf("err = %v, want %q", err, want)
		}
	}
	groupRefusal := func(mode string) string {
		return "nats_nkey_seed_file %s is writable by its group or open to others (mode " + mode + "); chmod g-w,o-rwx it, or mount it with defaultMode: 0440"
	}
	ownerRefusal := func(mode string) string {
		return "nats_nkey_seed_file %s is readable by its group or others (mode " + mode + "); chmod 0600 it"
	}

	t.Run("a file the reader owns", func(t *testing.T) {
		if got, err := ReadGroupSecretPointer("nats_nkey_seed_file", write("own-0600", 0o600)); err != nil || got != "seed" {
			t.Errorf("ReadGroupSecretPointer(0600) = %q, %v; want the trimmed secret", got, err)
		}
		refused(t, write("own-0440", 0o440), ownerRefusal("0440"))
		refused(t, write("own-0640", 0o640), ownerRefusal("0640"))
		refused(t, write("own-0604", 0o604), ownerRefusal("0604"))
		refused(t, fifo, "nats_nkey_seed_file names %s, which is not a regular file")
	})
	asReader := func(t *testing.T, uid int) {
		self := readerUID
		readerUID = func() int { return uid }
		t.Cleanup(func() { readerUID = self })
	}
	t.Run("a root-owned file", func(t *testing.T) {
		asReader(t, os.Geteuid()+1)
		root := mountOwner
		mountOwner = uint32(os.Geteuid())
		t.Cleanup(func() { mountOwner = root })
		for _, mode := range []os.FileMode{0o600, 0o440, 0o640} {
			if got, err := ReadGroupSecretPointer("nats_nkey_seed_file", write("root-"+mode.String(), mode)); err != nil || got != "seed" {
				t.Errorf("ReadGroupSecretPointer(%#o) = %q, %v; want the trimmed secret", mode, got, err)
			}
		}
		for _, mode := range []os.FileMode{0o604, 0o602, 0o660, 0o620, 0o644} {
			octal := fmt.Sprintf("%#o", mode)
			refused(t, write("refused-"+octal, mode), groupRefusal(octal))
		}
		refused(t, fifo, "nats_nkey_seed_file names %s, which is not a regular file")
	})
	t.Run("a file another non-root uid owns", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("the test's own files are root's")
		}
		asReader(t, os.Geteuid()+1)
		if got, err := ReadGroupSecretPointer("nats_nkey_seed_file", write("alice-0600", 0o600)); err != nil || got != "seed" {
			t.Errorf("ReadGroupSecretPointer(0600) = %q, %v; want the trimmed secret", got, err)
		}
		refused(t, write("alice-0640", 0o640), ownerRefusal("0640"))
		refused(t, write("alice-0440", 0o440), ownerRefusal("0440"))
	})
}

func TestMaterializeInstructionsWritesTheHeadedCopy(t *testing.T) {
	source := filepath.Join(t.TempDir(), "instructions.md")
	content := "Run `make check` before every push.\n\n- never force-push\n"
	if err := os.WriteFile(source, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(t.TempDir(), "state")

	written, err := ControllerConfig{InstructionsPath: source, Project: "sjawhar/legion"}.MaterializeInstructions(stateDir)
	if err != nil {
		t.Fatalf("MaterializeInstructions: %v", err)
	}
	if want := filepath.Join(stateDir, "deployment-instructions.md"); written != want {
		t.Errorf("path = %q, want %q", written, want)
	}
	got, err := os.ReadFile(written)
	if err != nil {
		t.Fatal(err)
	}
	if want := "# Deployment instructions (sjawhar/legion)\n\n" + content; string(got) != want {
		t.Errorf("contents = %q, want %q", got, want)
	}
}

func TestMaterializeInstructionsRefusesAnUnusableFile(t *testing.T) {
	dir := t.TempDir()
	blank := filepath.Join(dir, "blank.md")
	if err := os.WriteFile(blank, []byte("\n  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(dir, "absent.md")

	for _, tc := range []struct {
		name, path string
		unshaped   bool
		want       string
	}{
		{name: "blank", path: blank, want: "instructions file " + blank + " is empty"},
		{name: "absent", path: absent, want: "instructions file " + absent + " could not be read: "},
		{name: "a directory", path: dir, want: "instructions file " + dir + " could not be read: "},
		{name: "blank, written in no path's shape", path: blank, unshaped: true, want: "instructions names a file that is empty"},
		{name: "absent, written in no path's shape", path: absent, unshaped: true, want: "instructions names a file that could not be read: it does not exist"},
		{name: "a directory, written in no path's shape", path: dir, unshaped: true, want: "instructions names a file that could not be read: it is a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := filepath.Join(t.TempDir(), "state")
			_, err := ControllerConfig{InstructionsPath: tc.path, Project: "demo", instructionsUnshaped: tc.unshaped}.MaterializeInstructions(stateDir)
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to start %q", err, tc.want)
			}
			if tc.unshaped && strings.Contains(err.Error(), dir) {
				t.Fatalf("err = %v names the path, want the key alone", err)
			}
			if _, statErr := os.Stat(filepath.Join(stateDir, "deployment-instructions.md")); !os.IsNotExist(statErr) {
				t.Errorf("a refused file still wrote the copy (stat: %v)", statErr)
			}
		})
	}
}

func TestReadMemoryInstructionsAnswersTheFileOrRefusesIt(t *testing.T) {
	dir := instructionsDir(t)
	got, err := ReadMemoryInstructions(filepath.Join(dir, "memory.md"))
	if err != nil {
		t.Fatalf("ReadMemoryInstructions: %v", err)
	}
	if string(got) != instructionsContent {
		t.Errorf("contents = %q, want %q", got, instructionsContent)
	}
	for _, tc := range []struct {
		name, path, want string
	}{
		{name: "blank", path: "blank.md", want: "memory instructions file blank.md is empty"},
		{name: "absent", path: "absent.md", want: "memory instructions file absent.md could not be read: "},
		{name: "a directory", path: "sub", want: "memory instructions file sub could not be read: "},
		{name: "blank, at a path of no path's shape", path: filepath.Join(dir, "blank.md"), want: "memory instructions names a file that is empty"},
		{name: "absent, at a path of no path's shape", path: filepath.Join(dir, "absent.md"), want: "memory instructions names a file that could not be read: it does not exist"},
		{name: "a directory, at a path of no path's shape", path: dir, want: "memory instructions names a file that could not be read: it is a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadMemoryInstructions(tc.path)
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to start %q", err, tc.want)
			}
			if !pathShape(tc.path) && strings.Contains(err.Error(), dir) {
				t.Fatalf("the refusal %q names the path, which has no path's shape", err)
			}
		})
	}
}

const instructionsContent = "Read the tree's memory before you plan.\n\n- write what you learned\n"

func instructionsDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if pathShape(dir) {
		t.Fatalf("the test's directory %s has a path's shape, so no row names a path that has none", dir)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.md"), []byte(instructionsContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blank.md"), []byte("\n  \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	return dir
}

func TestReadVariantInstructionsAnswersTheFileOrRefusesIt(t *testing.T) {
	dir := instructionsDir(t)
	got, err := ReadVariantInstructions("memory", "memory", filepath.Join(dir, "memory.md"))
	if err != nil {
		t.Fatalf("ReadVariantInstructions: %v", err)
	}
	if string(got) != instructionsContent {
		t.Errorf("contents = %q, want %q", got, instructionsContent)
	}
	for _, tc := range []struct {
		name, path, want string
	}{
		{name: "blank", path: "blank.md", want: "instructions file blank.md of experiment memory variant memory is empty"},
		{name: "absent", path: "absent.md", want: "instructions file absent.md of experiment memory variant memory could not be read: "},
		{name: "a directory", path: "sub", want: "instructions file sub of experiment memory variant memory could not be read: "},
		{name: "blank, at a path of no path's shape", path: filepath.Join(dir, "blank.md"), want: "instructions of experiment memory variant memory names a file that is empty"},
		{name: "absent, at a path of no path's shape", path: filepath.Join(dir, "absent.md"),
			want: "instructions of experiment memory variant memory names a file that could not be read: it does not exist"},
		{name: "a directory, at a path of no path's shape", path: dir, want: "instructions of experiment memory variant memory names a file that could not be read: it is a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadVariantInstructions("memory", "memory", tc.path)
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to start %q", err, tc.want)
			}
			if !pathShape(tc.path) && strings.Contains(err.Error(), dir) {
				t.Fatalf("the refusal %q names the path, which has no path's shape", err)
			}
		})
	}
}

func TestWriteVariantInstructionsWritesTheHeadedCopyPerVariant(t *testing.T) {
	source := filepath.Join(t.TempDir(), "memory.md")
	content := "Your tree keeps a memory.\n\n- read it first\n"
	if err := os.WriteFile(source, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(t.TempDir(), "state")

	contents, err := ReadVariantInstructions("memory", "memory", source)
	if err != nil {
		t.Fatalf("ReadVariantInstructions: %v", err)
	}
	for _, tc := range []struct{ experiment, variant string }{
		{"memory", "memory"}, {"plan", "length-long"}, {"plan-length", "long"},
	} {
		variant := Variant{Name: tc.variant}
		if err := WriteVariantInstructions(contents, stateDir, "sjawhar/legion", tc.experiment, variant); err != nil {
			t.Fatalf("WriteVariantInstructions: %v", err)
		}
		written := VariantInstructionsFile(stateDir, tc.experiment, variant)
		if want := filepath.Join(stateDir, ExperimentsDir, tc.experiment, tc.variant+".md"); written != want {
			t.Errorf("VariantInstructionsFile = %q, want %q", written, want)
		}
		got, err := os.ReadFile(written)
		if err != nil {
			t.Fatal(err)
		}
		if want := "# " + tc.experiment + "/" + tc.variant + " instructions (sjawhar/legion)\n\n" + content; string(got) != want {
			t.Errorf("contents = %q, want %q", got, want)
		}
	}

	blockContents, err := ReadMemoryInstructions(source)
	if err != nil {
		t.Fatalf("ReadMemoryInstructions: %v", err)
	}
	block := Variant{Name: MemoryVariantMemory, MemoryBlock: true}
	if err := WriteVariantInstructions(blockContents, stateDir, "sjawhar/legion", MemoryExperimentName, block); err != nil {
		t.Fatalf("WriteVariantInstructions for the block's arm: %v", err)
	}
	written := VariantInstructionsFile(stateDir, MemoryExperimentName, block)
	if want := filepath.Join(stateDir, MemoryInstructionsFile); written != want {
		t.Errorf("VariantInstructionsFile for the block's arm = %q, want %q", written, want)
	}
	got, err := os.ReadFile(written)
	if err != nil {
		t.Fatal(err)
	}
	if want := "# Memory instructions (sjawhar/legion)\n\n" + content; string(got) != want {
		t.Errorf("the block's copy = %q, want %q", got, want)
	}

	refused := filepath.Join(t.TempDir(), "state")
	if _, err := ReadVariantInstructions("memory", "memory", filepath.Join(t.TempDir(), "absent.md")); err == nil {
		t.Fatal("a missing file was read")
	}
	if _, err := os.Stat(filepath.Join(refused, ExperimentsDir)); !os.IsNotExist(err) {
		t.Errorf("a refused file still wrote the copy (stat: %v)", err)
	}
}

func TestWriteRolePromptWritesTheWordsAsAParagraphOfTheirOwn(t *testing.T) {
	stateDir := t.TempDir()
	copied := RolePromptCopy(stateDir, "tester")
	if want := filepath.Join(stateDir, "role-prompts", "tester.md"); copied != want {
		t.Errorf("RolePromptCopy = %q, want %q", copied, want)
	}
	for _, words := range []string{"You are the tester. Run the checks and report pass or fail.", "You are the tester. Report each failing check by name."} {
		if err := WriteRolePrompt([]byte(words), stateDir, "tester"); err != nil {
			t.Fatalf("WriteRolePrompt: %v", err)
		}
		if got, err := os.ReadFile(copied); err != nil || string(got) != "\n"+words+"\n" {
			t.Errorf("the copy = %q, %v; want %q", got, err, "\n"+words+"\n")
		}
	}
}

func TestAFailedWriteAtAPathOfAPathsShapeNamesNoTemporaryFile(t *testing.T) {
	instructionsDir(t)
	long := Variant{Name: "long"}
	for _, tc := range []struct {
		name, copy, want string
		write            func() error
	}{
		{name: "the deployment's copy", copy: DeploymentInstructionsCopy("state"), want: "write " + DeploymentInstructionsCopy("state") + ": file exists",
			write: func() error { return WriteDeploymentInstructions([]byte("Look first.\n"), "state", "DEMO") }},
		{name: "a variant's copy", copy: VariantInstructionsFile("state", "plan", long), want: "write " + VariantInstructionsFile("state", "plan", long) + ": file exists",
			write: func() error { return WriteVariantInstructions([]byte("Look first.\n"), "state", "DEMO", "plan", long) }},
		{name: "a role's prompt copy", copy: RolePromptCopy("state", "tester"), want: "write the prompt's copy of role tester: file exists",
			write: func() error { return WriteRolePrompt([]byte("You are the tester."), "state", "tester") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !pathShape(tc.copy) {
				t.Fatalf("the copy %s has no path's shape, so the row writes at no path of a path's shape", tc.copy)
			}
			if err := os.MkdirAll(filepath.Join(tc.copy, "held"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := tc.write(); err == nil || err.Error() != tc.want {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
