package selection

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// legs expands a job's matrix: one leg of no values for a job without one, a static matrix as
// GitHub expands it, and a matrix built from a job's output from a recorded run of the step
// that builds it at this revision, or not at all.
func (wk *walk) legs(w *Workflow, job *Job) ([][]MatrixValue, *RecordedMatrix, error) {
	node := deref(job.Matrix)
	if node == nil {
		return [][]MatrixValue{nil}, nil, nil
	}
	if dynamicMatrix(node) {
		generator, describe, err := generatingStep(w, node)
		if err != nil {
			return nil, nil, fmt.Errorf("the matrix of %s: %w", job.Key, err)
		}
		recorded, held := wk.req.Matrices[MatrixKey{Workflow: w.Path, Job: job.Key, Generator: generator}]
		if !held {
			return nil, nil, fmt.Errorf("the matrix of %s is built at run time by %s, and no recorded run of that step as this revision holds it records its legs", job.Key, describe)
		}
		return nil, &recorded, nil
	}
	legs, err := expandMatrix(node)
	return legs, nil, err
}

// dynamicMatrix says whether a matrix reads an expression anywhere, so its legs are known only
// once a run evaluates it.
func dynamicMatrix(node *yaml.Node) bool {
	node = deref(node)
	if node == nil {
		return false
	}
	if node.Kind == yaml.ScalarNode {
		return strings.Contains(node.Value, "${{")
	}
	return slices.ContainsFunc(node.Content, dynamicMatrix)
}

var neededOutput = regexp.MustCompile(`\bneeds\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+)`)
var stepOutput = regexp.MustCompile(`\bsteps\.([A-Za-z0-9_-]+)\.outputs\b`)

// generatingStep is the digest of the steps whose outputs build a dynamic matrix, read through
// the job outputs its expressions name: a recorded expansion stands for a revision only where
// each of those steps is the same. It refuses a matrix whose generating step it cannot find.
func generatingStep(w *Workflow, node *yaml.Node) (string, string, error) {
	encoded, err := yaml.Marshal(node)
	if err != nil {
		return "", "", err
	}
	references := neededOutput.FindAllStringSubmatch(string(encoded), -1)
	if len(references) == 0 {
		return "", "", errors.New("it reads no job's output, so no step generates it")
	}
	digest := sha256.New()
	var names []string
	for _, ref := range references {
		job := w.Job(ref[1])
		if job == nil {
			return "", "", fmt.Errorf("it reads %s, a job the file does not hold", ref[0])
		}
		text := ""
		for _, f := range job.Outputs {
			if f.Key == ref[2] {
				text = f.Text
			}
		}
		steps := stepOutput.FindAllStringSubmatch(text, -1)
		if len(steps) == 0 {
			return "", "", fmt.Errorf("it reads %s, which no step of %s sets", ref[0], ref[1])
		}
		for _, s := range steps {
			found := false
			for _, step := range job.Steps {
				if step.ID == s[1] {
					fmt.Fprintf(digest, "%s/%s/%s=%s\n", ref[1], ref[2], step.ID, step.Digest)
					names = append(names, fmt.Sprintf("the step %s of %s", step.ID, ref[1]))
					found = true
				}
			}
			if !found {
				return "", "", fmt.Errorf("it reads %s, set by the step %s, which %s does not hold", ref[0], s[1], ref[1])
			}
		}
	}
	return hex.EncodeToString(digest.Sum(nil)), strings.Join(slices.Compact(names), " and "), nil
}

// GeneratorDigest is the digest a recorded expansion of a job's dynamic matrix is keyed by
// (MatrixKey.Generator), read from the workflow it ran at.
func GeneratorDigest(w *Workflow, job string) (string, error) {
	j := w.Job(job)
	if j == nil || j.Matrix == nil || !dynamicMatrix(j.Matrix) {
		return "", fmt.Errorf("%s has no matrix built at run time", job)
	}
	digest, _, err := generatingStep(w, j.Matrix)
	return digest, err
}

// expandMatrix expands a static matrix as GitHub does: the product of its axes in their order,
// less each leg an `exclude` entry matches, then each `include` entry added to every leg whose
// original values it leaves as they are, or as a leg of its own where it fits none.
func expandMatrix(node *yaml.Node) ([][]MatrixValue, error) {
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("a matrix that is no mapping")
	}
	type axis struct {
		key    string
		values []any
	}
	var axes []axis
	var include, exclude [][]MatrixValue
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, deref(node.Content[i+1])
		if value.Kind != yaml.SequenceNode {
			return nil, fmt.Errorf("the matrix's %s is no list", key)
		}
		switch key {
		case "include", "exclude":
			for _, item := range value.Content {
				pairs, err := matrixPairs(item)
				if err != nil {
					return nil, fmt.Errorf("the matrix's %s: %w", key, err)
				}
				if key == "include" {
					include = append(include, pairs)
				} else {
					exclude = append(exclude, pairs)
				}
			}
		default:
			values := make([]any, 0, len(value.Content))
			for _, item := range value.Content {
				values = append(values, yamlValue(item))
			}
			axes = append(axes, axis{key: key, values: values})
		}
	}
	var legs [][]MatrixValue
	if len(axes) > 0 {
		legs = [][]MatrixValue{{}}
		for _, a := range axes {
			next := make([][]MatrixValue, 0, len(legs)*len(a.values))
			for _, leg := range legs {
				for _, v := range a.values {
					next = append(next, append(slices.Clone(leg), MatrixValue{Key: a.key, Value: v}))
				}
			}
			legs = next
		}
	}
	original := map[string]bool{}
	for _, a := range axes {
		original[a.key] = true
	}
	for _, pairs := range exclude {
		legs = slices.DeleteFunc(legs, func(leg []MatrixValue) bool { return holds(leg, pairs) })
	}
	product := len(legs)
	for _, pairs := range include {
		added := false
		for i := range product {
			if !fits(legs[i], pairs, original) {
				continue
			}
			added = true
			for _, p := range pairs {
				legs[i] = setLegValue(legs[i], p)
			}
		}
		if !added {
			legs = append(legs, slices.Clone(pairs))
		}
	}
	if len(legs) == 0 {
		return nil, errors.New("the matrix has no leg")
	}
	return legs, nil
}

func matrixPairs(node *yaml.Node) ([]MatrixValue, error) {
	node = deref(node)
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, errors.New("an entry that is no mapping")
	}
	pairs := make([]MatrixValue, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		pairs = append(pairs, MatrixValue{Key: node.Content[i].Value, Value: yamlValue(node.Content[i+1])})
	}
	return pairs, nil
}

func legValue(leg []MatrixValue, key string) (any, bool) {
	for _, v := range leg {
		if v.Key == key {
			return v.Value, true
		}
	}
	return nil, false
}

// holds says whether a leg has every value of pairs, as an exclude entry matches a leg.
func holds(leg []MatrixValue, pairs []MatrixValue) bool {
	for _, p := range pairs {
		value, held := legValue(leg, p.Key)
		if !held || !reflect.DeepEqual(value, p.Value) {
			return false
		}
	}
	return true
}

// fits says whether an include entry leaves each of a leg's original values as it is.
func fits(leg []MatrixValue, pairs []MatrixValue, original map[string]bool) bool {
	for _, p := range pairs {
		if !original[p.Key] {
			continue
		}
		if value, held := legValue(leg, p.Key); held && !reflect.DeepEqual(value, p.Value) {
			return false
		}
	}
	return true
}

func setLegValue(leg []MatrixValue, p MatrixValue) []MatrixValue {
	for i := range leg {
		if leg[i].Key == p.Key {
			out := slices.Clone(leg)
			out[i].Value = p.Value
			return out
		}
	}
	return append(slices.Clone(leg), p)
}
