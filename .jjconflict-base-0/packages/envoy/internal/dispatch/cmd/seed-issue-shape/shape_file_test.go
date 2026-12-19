package seedissueshape

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// readShapes is the shapes the file at path holds: a JSON list of shapes, or one shape, the
// one-object file of the seed before, whose issue is SHAPE-1 of project SHAPE with its other
// issues in the same project, as that seed wrote them, or with projects named one copy of it in
// each (asProjectCopies). It refuses a file it cannot read, a shape it cannot decode or that names
// a field Shape does not have, a file that holds anything after the list or the shape, a shape the
// seed cannot write (Shape.refusal), two shapes of one issue, and an artifact two shapes give one
// owner: a file of two values would otherwise seed the first and read nothing of the rest. It
// refuses projects beside a list, or beside a one-object shape that names its issue, since each
// names its issues itself.
func readShapes(path string, projects []string) ([]Shape, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the shapes: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var shapes []Shape
	if trimmed := bytes.TrimLeft(raw, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
		if err := decoder.Decode(&shapes); err != nil {
			return nil, fmt.Errorf("decode the shapes: %w", err)
		}
		if len(projects) > 0 {
			return nil, fmt.Errorf("the shape file %s is a list, which names its issues itself, and %s copies the one shape of a one-object file", path, projectsEnv)
		}
	} else {
		var shape Shape
		if err := decoder.Decode(&shape); err != nil {
			return nil, fmt.Errorf("decode the shape: %w", err)
		}
		switch {
		case len(projects) == 0:
			shapes = []Shape{asOneObjectFile(shape)}
		case shape.Key != "":
			return nil, fmt.Errorf("the shape of %s names its issue %s, and %s copies a shape that names none", path, shape.Key, projectsEnv)
		default:
			shapes = asProjectCopies(shape, projects)
		}
	}
	var rest json.RawMessage
	switch err := decoder.Decode(&rest); {
	case err == nil:
		return nil, fmt.Errorf("the shape file %s holds a second value after its shapes; a shape file holds one JSON list or object and nothing after it", path)
	case !errors.Is(err, io.EOF):
		return nil, fmt.Errorf("the shape file %s holds more than its shapes (%w); a shape file holds one JSON list or object and nothing after it", path, err)
	}
	if refusal := shapesRefusal(shapes); refusal != "" {
		return nil, fmt.Errorf("the shapes: %s", refusal)
	}
	return shapes, nil
}

// asOneObjectFile is shape as a one-object file holds it: of SHAPE-1, its other issues in
// project SHAPE, where it names no key.
func asOneObjectFile(shape Shape) Shape {
	if shape.Key == "" {
		shape.Key, shape.SourcesProject = defaultKey, defaultProject
	}
	return shape
}

// shapesRefusal is the first rule of a file of shapes that shapes break, or "": each shape's own
// (Shape.refusal), one shape of an issue, and one artifact of an owner's name.
func shapesRefusal(shapes []Shape) string {
	if len(shapes) == 0 {
		return "the file holds no shape"
	}
	keys := map[string]int{}
	artifacts := map[string]int{}
	for index, shape := range shapes {
		if refusal := shape.refusal(); refusal != "" {
			return fmt.Sprintf("shape %d (%s): %s", index+1, shapeName(shape), refusal)
		}
		if shape.Key != "" {
			if first, held := keys[shape.Key]; held {
				return fmt.Sprintf("shapes %d and %d are both of %s", first, index+1, shape.Key)
			}
			keys[shape.Key] = index + 1
		}
		for _, a := range shape.Artifacts {
			kind, owner := a.owner(ownerIssue, shape.Key)
			ref := refKey(kind, owner, a.Name)
			if first, held := artifacts[ref]; held && first != index+1 {
				return fmt.Sprintf("shapes %d and %d both give the artifact %s", first, index+1, ref)
			}
			artifacts[ref] = index + 1
		}
	}
	return ""
}

// shapePath is where the shape file name names stands: an absolute name as it is, and a relative
// one under the module's root, the nearest directory at or above the test's working directory
// that holds go.mod. go test runs the test in its package's directory, and the command that names
// the file starts at the module's root.
func shapePath(name string) (string, error) {
	if filepath.IsAbs(name) {
		return name, nil
	}
	working, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("read the working directory: %w", err)
	}
	for directory := working; ; {
		if _, err := os.Stat(filepath.Join(directory, "go.mod")); err == nil {
			return filepath.Join(directory, name), nil
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return "", fmt.Errorf("no directory at or above %s holds go.mod, so %s, a relative name, is read from no module root", working, name)
		}
		directory = parent
	}
}

// TestASeedRefusesAShapeFileThatHoldsMoreThanTheShape holds readShapes, the read of the shape
// file a seed makes before it opens the database, to refusing a file that holds anything after
// its shapes: a file of two values, or of a value and anything after it, would otherwise seed the
// first value and read nothing of the rest. It is refused a second value after the shape, and a
// stray `]`, which a read that asked only whether another value follows (json.Decoder.More) would
// take for the file's end, in both of a file's forms. The controls are the one-object form alone,
// read as SHAPE-1 of project SHAPE as the seed before seeded it, and the list form, each ending in
// a newline as an editor or jq writes one, so each refused file differs from its control only by
// the value after it. Each is read as the shapes it was written from, so a refusal is told from a
// read that refuses every file. Two shapes of one issue, and an artifact two shapes give one owner,
// are refused too. With projects named (ISSUE_SHAPE_PROJECTS), the one-object form is read as one
// copy of its shape in each project, and a list, or a one-object shape that names its issue, is
// refused.
func TestASeedRefusesAShapeFileThatHoldsMoreThanTheShape(t *testing.T) {
	t.Parallel()
	one, err := json.Marshal(checkedShape())
	if err != nil {
		t.Fatal(err)
	}
	list, err := json.Marshal(checkedShapes())
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	// write is the path of a file of directory named name that holds content.
	write := func(name string, content []byte) string {
		t.Helper()
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	asOneObject := asOneObjectFile(checkedShape())
	for _, form := range []struct {
		name string
		file []byte
		want []Shape
	}{
		{"object", one, []Shape{asOneObject}},
		{"list", list, checkedShapes()},
	} {
		if read, err := readShapes(write(form.name+".json", slices.Concat(form.file, []byte("\n"))), nil); err != nil || !reflect.DeepEqual(read, form.want) {
			t.Fatalf("readShapes of the %s form alone = %+v, %v; want %+v and no error, so this test cannot tell a refused shape file from a read one",
				form.name, read, err, form.want)
		}
		for _, file := range []struct{ name, holds, after string }{
			{"second.json", "a second value", `{"docs": -1}`},
			{"bracket.json", "a stray ]", `]`},
		} {
			path := write(form.name+"-"+file.name, slices.Concat(form.file, []byte("\n"+file.after+"\n")))
			if read, err := readShapes(path, nil); err == nil {
				t.Errorf("readShapes of a shape file of the %s form that holds %s after its shapes = %+v and no error; want the file refused",
					form.name, file.holds, read)
			}
		}
	}
	if read, err := readShapes(write("projects.json", one), checkedProjects); err != nil ||
		!reflect.DeepEqual(read, asProjectCopies(checkedShape(), checkedProjects)) {
		t.Errorf("readShapes of the one-object form with the projects %v = %+v, %v; want a copy in each and no error",
			checkedProjects, read, err)
	}
	keyed, err := json.Marshal(asOneObject)
	if err != nil {
		t.Fatal(err)
	}
	for _, refused := range []struct {
		holds string
		file  []byte
	}{
		{"a list", list},
		{"a one-object shape that names its issue", keyed},
	} {
		if read, err := readShapes(write("projects-refused.json", refused.file), checkedProjects); err == nil {
			t.Errorf("readShapes of %s with the projects %v = %+v and no error; want it refused", refused.holds, checkedProjects, read)
		}
	}
	twice := checkedShapes()
	twice = append(twice, twice[0])
	sameArtifact := checkedShapes()
	sameArtifact[2].Artifacts = append(sameArtifact[2].Artifacts, sameArtifact[1].Artifacts[0])
	for _, refused := range []struct {
		holds  string
		shapes []Shape
	}{
		{"two shapes of one issue", twice},
		{"an artifact two shapes give one owner", sameArtifact},
	} {
		file, err := json.Marshal(refused.shapes)
		if err != nil {
			t.Fatal(err)
		}
		if read, err := readShapes(write("refused.json", file), nil); err == nil {
			t.Errorf("readShapes of a file of %s = %+v and no error; want it refused", refused.holds, read)
		}
	}
}
