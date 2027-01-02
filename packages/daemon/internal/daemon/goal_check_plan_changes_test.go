package daemon

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
)

type goalLivePlanChange struct{ task, what string }

type goalLivePlanRead struct {
	plan   planmodel.Plan
	serves map[string]string
}

func goalLiveReadPlan(document dispatch.DocumentVersion, reference string) (goalLivePlanRead, error) {
	blocks := make([]planmodel.Block, len(document.Blocks))
	read := goalLivePlanRead{serves: map[string]string{}}
	for i, block := range document.Blocks {
		blocks[i] = planmodel.Block(block)
		if block.Type == planmodel.TaskBlockType {
			read.serves[block.ID] = block.Attributes["serves"]
		}
	}
	parsed, err := planmodel.FromBlocks(document.ArtifactID, reference, document.Version, blocks)
	if err != nil {
		return goalLivePlanRead{}, fmt.Errorf("read version %d of plan %s: %w", document.Version, document.ArtifactID, err)
	}
	read.plan = parsed
	return read, nil
}

type goalLivePlanField struct{ name, value string }

type goalLivePlanUnit struct {
	label  string
	fields []goalLivePlanField
}

func goalLivePlanFields(value reflect.Value, skip ...string) ([]goalLivePlanField, error) {
	var fields []goalLivePlanField
	for i := range value.NumField() {
		field, name := value.Field(i), value.Type().Field(i).Name
		if slices.Contains(skip, name) {
			continue
		}
		if field.Kind() == reflect.Pointer && field.Type().Elem().Kind() == reflect.Struct {
			if field.IsNil() {
				field = reflect.New(field.Type().Elem())
			}
			inner, err := goalLivePlanFields(field.Elem())
			if err != nil {
				return nil, err
			}
			fields = append(fields, inner...)
			continue
		}
		encoded, err := json.Marshal(field.Interface())
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", name, err)
		}
		fields = append(fields, goalLivePlanField{strings.ToLower(name), string(encoded)})
	}
	return fields, nil
}

func goalLivePlanUnits(read goalLivePlanRead) ([]goalLivePlanUnit, error) {
	var units []goalLivePlanUnit
	for _, task := range read.plan.Tasks {
		fields, err := goalLivePlanFields(reflect.ValueOf(task), "ID", "BlockID")
		if err != nil {
			return nil, fmt.Errorf("task %s: %w", task.ID, err)
		}
		serves, err := json.Marshal(read.serves[task.ID])
		if err != nil {
			return nil, fmt.Errorf("task %s: %w", task.ID, err)
		}
		units = append(units, goalLivePlanUnit{task.ID, append(fields, goalLivePlanField{"serves", string(serves)})})
	}
	for _, role := range read.plan.Roles {
		fields, err := goalLivePlanFields(reflect.ValueOf(role), "Name")
		if err != nil {
			return nil, fmt.Errorf("role %s: %w", role.Name, err)
		}
		units = append(units, goalLivePlanUnit{"role " + role.Name, fields})
	}
	return units, nil
}

func goalLivePlanChanges(before, after goalLivePlanRead) ([]goalLivePlanChange, error) {
	was, err := goalLivePlanUnits(before)
	if err != nil {
		return nil, err
	}
	is, err := goalLivePlanUnits(after)
	if err != nil {
		return nil, err
	}
	old := make(map[string][]goalLivePlanField, len(was))
	for _, unit := range was {
		old[unit.label] = unit.fields
	}
	kept := make(map[string]bool, len(is))
	var changes []goalLivePlanChange
	for _, unit := range is {
		kept[unit.label] = true
		fields, found := old[unit.label]
		if !found {
			changes = append(changes, goalLivePlanChange{unit.label, "added"})
			continue
		}
		var what []string
		for i, field := range unit.fields {
			switch {
			case field.value == fields[i].value:
			case field.name == "text", field.name == "prompt":
				what = append(what, field.name+" changed")
			default:
				what = append(what, fmt.Sprintf("%s changed from %s to %s", field.name, fields[i].value, field.value))
			}
		}
		if len(what) != 0 {
			changes = append(changes, goalLivePlanChange{unit.label, strings.Join(what, "; ")})
		}
	}
	for _, unit := range was {
		if !kept[unit.label] {
			changes = append(changes, goalLivePlanChange{unit.label, "removed"})
		}
	}
	return changes, nil
}
