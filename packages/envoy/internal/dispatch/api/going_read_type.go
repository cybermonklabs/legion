package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type goingTypeField struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

type goingTypeRelation struct {
	Kind string `json:"kind"`
	To   string `json:"to"`
}

type goingTypeSchema struct {
	Type       string              `json:"type,omitempty"`
	Fields     []goingTypeField    `json:"fields,omitzero"`
	Relations  []goingTypeRelation `json:"relations,omitzero"`
	Blocks     []string            `json:"blocks,omitempty"`
	KnownTypes []string            `json:"known_types,omitempty"`
}

// goingReadType takes the person resolved by the caller's read gate. It describes schemas, not
// records: it opens no candidate or write route, and the schema does not depend on project access.
func (s *server) goingReadType(ctx context.Context, caller model.Actor, raw json.RawMessage) (agentwire.CallAnswer, error) {
	if caller.Kind != "user" || caller.ID == "" || !caller.Proven {
		return agentwire.CallAnswer{}, fmt.Errorf("read_type needs a resolved person")
	}
	var args map[string]string
	if err := json.Unmarshal(raw, &args); err != nil || len(args) != 1 || strings.TrimSpace(args["type"]) == "" {
		return agentwire.CallAnswer{}, GoingArgumentError{Action: "read_type", Reason: "name one type as a nonempty string"}
	}
	kind := args["type"]

	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return agentwire.CallAnswer{}, fmt.Errorf("begin the read of the type schema: %w", err)
	}
	defer tx.Rollback(ctx)
	types, err := schemanodes.StoreTypesIn(ctx, tx)
	if err != nil {
		return agentwire.CallAnswer{}, fmt.Errorf("read the store's type schema: %w", err)
	}

	// These two editing tools describe the public issue and document arguments. Other types
	// come from the store's schema nodes; neither lookup lists or opens instances of a type.
	issue, hasIssue := goingtools.Lookup("dispatch_issue_update")
	document, hasDocument := goingtools.Lookup("dispatch_doc_edit")
	schema := goingTypeSchema{Type: kind, Fields: []goingTypeField{}, Relations: []goingTypeRelation{}}
	switch {
	case kind == "issue" && hasIssue:
		schema.addTool(issue, nil)
	case kind == "document" && hasDocument:
		var installed struct {
			Types []pmdoc.BlockTypeSchema `json:"types"`
		}
		if err := json.Unmarshal(pmdoc.SchemaJSON(), &installed); err != nil {
			return agentwire.CallAnswer{}, fmt.Errorf("read the installed block schema: %w", err)
		}
		schema.Blocks = make([]string, 0, len(installed.Types))
		for _, block := range installed.Types {
			schema.Blocks = append(schema.Blocks, block.Name)
		}
		schema.addTool(document, installed.Types)
	default:
		if i := slices.IndexFunc(types, func(typ schemanodes.StoreType) bool { return typ.Name == kind }); i >= 0 {
			schema.Fields = make([]goingTypeField, 0, len(types[i].Attributes))
			for _, attribute := range types[i].Attributes {
				schema.Fields = append(schema.Fields, goingTypeField{Name: attribute.Name, Type: string(attribute.Kind)})
			}
		} else {
			known := make([]string, 0, len(types)+2)
			for _, typ := range types {
				known = append(known, typ.Name)
			}
			if hasIssue {
				known = append(known, "issue")
			}
			if hasDocument {
				known = append(known, "document")
			}
			slices.Sort(known)
			schema = goingTypeSchema{KnownTypes: slices.Compact(known)}
		}
	}

	body, err := json.Marshal(schema)
	if err != nil {
		return agentwire.CallAnswer{}, fmt.Errorf("encode the type schema: %w", err)
	}
	if len(body) > agentwire.CallBodyLimit {
		return agentwire.CallAnswer{}, fmt.Errorf("the type schema exceeds the call body limit")
	}
	return agentwire.CallAnswer{Status: http.StatusOK, Body: body, ContentType: "application/json"}, nil
}

func (s *goingTypeSchema) addTool(tool goingtools.Tool, blocks []pmdoc.BlockTypeSchema) {
	s.Fields = make([]goingTypeField, 0, len(tool.Spec.Arguments))
	for _, field := range tool.Spec.Arguments {
		s.Fields = append(s.Fields, goingTypeField{Name: field.Name, Type: string(field.Kind), Required: field.Required})
	}
	add := func(kind, to string) {
		relation := goingTypeRelation{Kind: kind, To: to}
		if !slices.Contains(s.Relations, relation) {
			s.Relations = append(s.Relations, relation)
		}
	}
	for _, route := range tool.Routes {
		for _, kind := range route.Relations {
			switch kind {
			case "child_of", "blocked_by":
				add(kind, "issue")
			case "affects":
				add(kind, "component")
			case "mentions":
				for _, target := range refs.ResolvableKinds() {
					add(kind, target)
				}
			default:
				for _, block := range blocks {
					for _, attribute := range block.Attributes {
						if attribute.Name != kind || attribute.Kind != pmdoc.BlockAttributeBlockList {
							continue
						}
						if len(attribute.Targets) == 0 {
							add(kind, refs.BlockNodeKind)
						}
						for _, target := range attribute.Targets {
							add(kind, target)
						}
					}
				}
			}
		}
	}
}
