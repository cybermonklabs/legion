package main

import (
	"fmt"
	"go/ast"
	"reflect"
	"strconv"
	"strings"
)

type structRef struct {
	src  *source
	spec *ast.TypeSpec
	decl *ast.GenDecl
}

func (r structRef) doc() string { return docOf(r.spec.Doc, r.decl.Doc) }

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

func (g *graph) structOf(src *source, file *ast.File, e ast.Expr) (structRef, bool, error) {
	switch x := e.(type) {
	case *ast.Ident:
		ts, gd := src.typeSpec(x.Name)
		if ts == nil {
			return structRef{}, false, nil
		}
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

type jsonField struct {
	Name, Type, Doc string
	Object          *structRef
	Many            bool
}

func (g *graph) fields(ref structRef) ([]jsonField, error) {
	st, ok := ref.spec.Type.(*ast.StructType)
	if !ok {
		return nil, fmt.Errorf("%s: %s is not a struct", ref.src.at(ref.spec), ref.spec.Name.Name)
	}
	file := ref.src.fileOf(ref.spec)
	var out []jsonField
	direct := map[string]bool{}
	promoted := map[int]bool{}
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 && f.Tag == nil {
			embedded, ok, err := g.structOf(ref.src, file, f.Type)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, fmt.Errorf("%s: an embedded JSON field must be a struct", ref.src.at(f))
			}
			fields, err := g.fields(embedded)
			if err != nil {
				return nil, err
			}
			for _, field := range fields {
				promoted[len(out)] = true
				out = append(out, field)
			}
			continue
		}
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
		direct[name] = true
		doc := docOf(f.Doc, f.Comment)
		if doc == "" {
			return nil, fmt.Errorf("%s: field %s of %s has no doc comment saying what it is", ref.src.at(f), f.Names[0].Name, ref.spec.Name.Name)
		}
		field := jsonField{Name: name, Doc: doc}
		field.Type, err = g.jsonType(ref.src, file, f.Type, &field)
		if err != nil {
			return nil, err
		}
		for option := range strings.SplitSeq(options, ",") {
			if option == "omitempty" || option == "omitzero" {
				field.Type += " or absent"
				break
			}
		}
		out = append(out, field)
	}
	visible := out[:0]
	for i, field := range out {
		if !promoted[i] || !direct[field.Name] {
			visible = append(visible, field)
		}
	}
	return visible, nil
}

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

func (g *graph) jsonType(src *source, file *ast.File, e ast.Expr, field *jsonField) (string, error) {
	switch x := e.(type) {
	case *ast.StarExpr:
		inner, err := g.jsonType(src, file, x.X, field)
		return inner + " or null", err
	case *ast.ArrayType:
		if id, ok := x.Elt.(*ast.Ident); x.Len == nil && ok && id.Name == "byte" {
			return "base64 string or null", nil
		}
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
		name := x.Name
		if ts, _ := src.typeSpec(name); ts != nil {
			if underlying, ok := ts.Type.(*ast.Ident); ok {
				name = underlying.Name
			}
		}
		switch name {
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

func (g *graph) writeFields(b *strings.Builder, ref structRef, path string) error {
	return g.writeFieldsBelow(b, ref, path, map[string]string{})
}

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
