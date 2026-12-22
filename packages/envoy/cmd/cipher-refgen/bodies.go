package main

import (
	"fmt"
	"go/ast"
	"reflect"
	"strconv"
	"strings"
)

// structRef is a named struct type, the declaration holding it, and the package that declares it.
type structRef struct {
	src  *source
	spec *ast.TypeSpec
	decl *ast.GenDecl
}

// doc is the type's doc comment, or its declaration's when the type is declared alone.
func (r structRef) doc() string { return docOf(r.spec.Doc, r.decl.Doc) }

// pkg parses one of the broker's own packages, once.
func (g *graph) pkg(dir string) (*source, error) {
	if src, ok := g.pkgs[dir]; ok {
		return src, nil
	}
	src, err := parseDir(g.src.root, dir)
	if err != nil {
		return nil, err
	}
	g.pkgs[dir] = src
	return src, nil
}

// structOf is the named struct type e names from a file of src: one of src's own types, or
// pkg.Name from one of the broker's packages. ok is false for any other type.
func (g *graph) structOf(src *source, file *ast.File, e ast.Expr) (structRef, bool, error) {
	switch x := e.(type) {
	case *ast.Ident:
		ts, gd := src.typeSpec(x.Name)
		if ts == nil {
			return structRef{}, false, nil
		}
		// A name for another package's type — `type answer = pkg.Answer`, which a route uses so
		// its answer is documented from the type that defines it — resolves to that type.
		if sel, ok := ts.Type.(*ast.SelectorExpr); ok {
			return g.structOf(src, src.fileOf(ts), sel)
		}
		_, isStruct := ts.Type.(*ast.StructType)
		return structRef{src, ts, gd}, isStruct, nil
	case *ast.SelectorExpr:
		pkgName, ok := x.X.(*ast.Ident)
		if !ok {
			return structRef{}, false, nil
		}
		dir, ok := importDir(file, pkgName.Name)
		if !ok {
			return structRef{}, false, nil
		}
		other, err := g.pkg(dir)
		if err != nil {
			return structRef{}, false, err
		}
		ts, gd := other.typeSpec(x.Sel.Name)
		if ts == nil {
			return structRef{}, false, fmt.Errorf("%s declares no type %s", dir, x.Sel.Name)
		}
		_, isStruct := ts.Type.(*ast.StructType)
		return structRef{other, ts, gd}, isStruct, nil
	}
	return structRef{}, false, nil
}

// jsonField is one JSON field of a struct type, with the object it holds when it holds one.
type jsonField struct {
	Name, Type, Doc string
	Object          *structRef
	Many            bool // the field is an array of Object
}

// fields reads a struct type's JSON fields from their tags, refusing a field with no doc comment
// saying what it is or a type refgen cannot name as JSON.
func (g *graph) fields(ref structRef) ([]jsonField, error) {
	st, ok := ref.spec.Type.(*ast.StructType)
	if !ok {
		return nil, fmt.Errorf("%s: %s is not a struct", ref.src.at(ref.spec), ref.spec.Name.Name)
	}
	file := ref.src.fileOf(ref.spec)
	var out []jsonField
	for _, f := range st.Fields.List {
		if f.Tag == nil || len(f.Names) != 1 {
			return nil, fmt.Errorf("%s: every field of %s is one named field with a json tag", ref.src.at(f), ref.spec.Name.Name)
		}
		tag, err := strconv.Unquote(f.Tag.Value)
		if err != nil {
			return nil, err
		}
		jsonTag, ok := reflect.StructTag(tag).Lookup("json")
		if !ok {
			return nil, fmt.Errorf("%s: field %s of %s has no json tag", ref.src.at(f), f.Names[0].Name, ref.spec.Name.Name)
		}
		if jsonTag == "-" {
			// A field the body writes itself, not as this struct's own JSON: one tagged
			// refgen:"store-settings" is each store's own settings fields, written after the
			// fields above (settingsResponse.MarshalJSON).
			if _, ok := reflect.StructTag(tag).Lookup("refgen"); ok {
				storeFields, err := g.storeSettingsFields(reflect.StructTag(tag).Get("refgen"), ref.src.at(f))
				if err != nil {
					return nil, err
				}
				out = append(out, storeFields...)
			}
			continue
		}
		name, options, _ := strings.Cut(jsonTag, ",")
		doc := docOf(f.Doc, f.Comment)
		if doc == "" {
			return nil, fmt.Errorf("%s: field %s of %s has no doc comment saying what it is", ref.src.at(f), f.Names[0].Name, ref.spec.Name.Name)
		}
		field := jsonField{Name: name, Doc: doc}
		field.Type, err = g.jsonType(ref.src, file, f.Type, &field)
		if err != nil {
			return nil, err
		}
		// encoding/json leaves a field of either option out of an answer where it is empty or zero.
		for option := range strings.SplitSeq(options, ",") {
			if option == "omitempty" || option == "omitzero" {
				field.Type += " or absent"
				break
			}
		}
		out = append(out, field)
	}
	return out, nil
}

// storeSettingsFields is the JSON fields the backends' own SettingsFields structs declare, in
// registry file order — every secret store's, then each caller identity provider that answers a
// field of its own — for a body field tagged refgen:"store-settings". A store with no such struct
// is a mistake, since every store answers its own settings; a provider with none simply adds no
// field. Any other refgen tag is a mistake, named at where.
func (g *graph) storeSettingsFields(tag, where string) ([]jsonField, error) {
	if tag != "store-settings" {
		return nil, fmt.Errorf("%s: refgen:%q is no tag refgen knows; the one it knows is store-settings", where, tag)
	}
	ids, err := registryIDs(g.src.root, storeRegistryDir, "backends.go")
	if err != nil {
		return nil, err
	}
	var out []jsonField
	for _, id := range ids {
		store, err := g.pkg(storeDir + id)
		if err != nil {
			return nil, err
		}
		ts, gd := store.typeSpec("SettingsFields")
		if ts == nil {
			return nil, fmt.Errorf("%s: the %s store declares no SettingsFields, so its settings fields are documented nowhere", where, id)
		}
		fields, err := g.fields(structRef{store, ts, gd})
		if err != nil {
			return nil, err
		}
		out = append(out, fields...)
	}
	providers, err := providerPackages(g.src.root, g.pkg)
	if err != nil {
		return nil, err
	}
	for _, provider := range providers {
		ts, gd := provider.typeSpec("SettingsFields")
		if ts == nil {
			continue
		}
		fields, err := g.fields(structRef{provider, ts, gd})
		if err != nil {
			return nil, err
		}
		out = append(out, fields...)
	}
	return out, nil
}

// jsonType names a Go field type as its JSON appears on the wire: a pointer is the value or null,
// a slice an array, a time.Time an RFC 3339 string, and a named struct an object, which it records
// on field so its own fields can be listed.
func (g *graph) jsonType(src *source, file *ast.File, e ast.Expr, field *jsonField) (string, error) {
	switch x := e.(type) {
	case *ast.StarExpr:
		inner, err := g.jsonType(src, file, x.X, field)
		return inner + " or null", err
	case *ast.ArrayType:
		inner, err := g.jsonType(src, file, x.Elt, field)
		if field.Object != nil {
			field.Many = true
			return "array of objects", err
		}
		return "array of " + inner + "s", err
	case *ast.MapType:
		key, ok := x.Key.(*ast.Ident)
		if !ok || key.Name != "string" {
			break
		}
		inner, err := g.jsonType(src, file, x.Value, field)
		return "object of " + inner + " values", err
	case *ast.Ident:
		switch x.Name {
		case "string":
			return "string", nil
		case "bool":
			return "boolean", nil
		case "int", "int32", "int64", "float64":
			return "number", nil
		}
	case *ast.SelectorExpr:
		pkgName, named := x.X.(*ast.Ident)
		switch {
		case named && pkgName.Name == "time" && x.Sel.Name == "Time":
			return "string (RFC 3339 time)", nil
		case named && pkgName.Name == "json" && x.Sel.Name == "RawMessage":
			// A json.RawMessage is a document the broker passes through exactly as it holds it,
			// so the page names it as the JSON it is rather than listing fields the Go type
			// does not have. store.GrantLogEvent.Raw, which the grant-log route answers, is the
			// field that drove this: an audit row's own detail object, whose keys belong to
			// that row's kind and vary with it.
			return "any JSON value", nil
		}
	}
	ref, ok, err := g.structOf(src, file, e)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("%s: refgen cannot name this field's JSON type", src.at(e))
	}
	field.Object = &ref
	return "object", nil
}

// writeFields writes a table of ref's JSON fields, then one for each object a field holds, each
// titled with the object's path from the body (path is "" for the body itself). A field whose
// object is a type already listed above it on its path, as a recursive type's own field is (an
// RFC 8693 act claim nests an act of the same shape), gets one line naming the table that lists
// that type's fields: a table of its own would hold the same field again, without end.
func (g *graph) writeFields(b *strings.Builder, ref structRef, path string) error {
	return g.writeFieldsBelow(b, ref, path, map[string]string{})
}

// writeFieldsBelow is writeFields under listed, the path each type above ref on its path is listed
// at, keyed by its package directory and name.
func (g *graph) writeFieldsBelow(b *strings.Builder, ref structRef, path string, listed map[string]string) error {
	fields, err := g.fields(ref)
	if err != nil {
		return err
	}
	b.WriteString("| Field | Type | Description |\n| --- | --- | --- |\n")
	for _, f := range fields {
		fmt.Fprintf(b, "| `%s` | `%s` | %s |\n", f.Name, cellCode(f.Type), cell(capitalize(f.Doc)))
	}
	key := ref.src.dir + "." + ref.spec.Name.Name
	listed[key] = path
	defer delete(listed, key)
	for _, f := range fields {
		if f.Object == nil {
			continue
		}
		sub := f.Name
		if path != "" {
			sub = path + "." + f.Name
		}
		if f.Many {
			sub += "[]"
		}
		if at, ok := listed[f.Object.src.dir+"."+f.Object.spec.Name.Name]; ok {
			table := "the body's table"
			if at != "" {
				table = "the table of `" + at + "`"
			}
			fmt.Fprintf(b, "\n`%s` holds the fields %s lists.\n", sub, table)
			continue
		}
		fmt.Fprintf(b, "\nFields of `%s`:\n\n", sub)
		if err := g.writeFieldsBelow(b, *f.Object, sub, listed); err != nil {
			return err
		}
	}
	return nil
}
