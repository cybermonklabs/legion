package main

import (
	"fmt"
	"go/ast"
)

// noAccountType is the error a caller identity provider answers for a token that verifies and
// names no account, and noAccountField its field that carries the refusal an API route writes
// (api's identityAccount: errors.As(err, &none), then none.Reason).
const (
	noAccountType  = "identity.NoAccountError"
	noAccountField = "Reason"
)

// providerPackages is the package of each caller identity provider this tree registers, in
// registry file order: every rule that reads what the providers declare walks them through here.
func (g *graph) providerPackages() ([]*source, error) {
	kinds, err := registryIDs(g.src.root, identityRegistryDir, "boot.go")
	if err != nil {
		return nil, err
	}
	out := make([]*source, 0, len(kinds))
	for _, kind := range kinds {
		provider, err := g.pkg(identityDir + kind)
		if err != nil {
			return nil, err
		}
		out = append(out, provider)
	}
	return out, nil
}

// providerReasons is every sentence the registered providers give a token that verifies and names
// no account, for a refusal whose message is that error's own field: a selector X.Reason whose X
// the handler declared a *identity.NoAccountError. Which sentence the API writes is the caller's
// kind, so the page lists every one: the Reason of each NoAccountError literal the providers'
// packages build, in registry file order and then source order. It answers nil for any other
// message, which leaves it varies, and refuses, naming where, a NoAccountError literal it cannot
// read: one whose fields are not named, and one whose Reason is no string it can spell out.
func (g *graph) providerReasons(info funcInfo, message ast.Expr) ([]string, error) {
	sel, ok := message.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != noAccountField {
		return nil, nil
	}
	base, ok := sel.X.(*ast.Ident)
	if !ok || info.declared[base.Name] != noAccountType {
		return nil, nil
	}
	providers, err := g.providerPackages()
	if err != nil {
		return nil, err
	}
	var reasons []string
	for _, provider := range providers {
		for _, file := range provider.files {
			var walkErr error
			ast.Inspect(file, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok || walkErr != nil || qualifiedType(lit.Type) != noAccountType {
					return walkErr == nil
				}
				reason, err := fieldString(provider, file, lit, noAccountField)
				if err != nil {
					walkErr = fmt.Errorf("%s: %w", provider.at(lit), err)
					return false
				}
				reasons = append(reasons, reason)
				return true
			})
			if walkErr != nil {
				return nil, walkErr
			}
		}
	}
	return reasons, nil
}

// fieldString is the string the composite literal lit sets its field named field to. It refuses a
// literal whose fields are not named, since which value is which field is then the declaration's
// order, and a value it cannot spell out; a literal that leaves the field unset is refused too.
func fieldString(src *source, file *ast.File, lit *ast.CompositeLit, field string) (string, error) {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			return "", fmt.Errorf("a %s literal whose fields are not named, so refgen cannot tell which value is its %s; name them", qualifiedType(lit.Type), field)
		}
		if key, ok := kv.Key.(*ast.Ident); !ok || key.Name != field {
			continue
		}
		value, ok := stringValue(src, file, kv.Value)
		if !ok {
			return "", fmt.Errorf("a %s literal whose %s is no string literal or string constant", qualifiedType(lit.Type), field)
		}
		return value, nil
	}
	return "", fmt.Errorf("a %s literal that sets no %s", qualifiedType(lit.Type), field)
}

// stringValue is the string an expression spells: a string literal, a string constant of src, or
// another of the broker's packages' string constant (pkg.Name). It answers false for anything
// else.
func stringValue(src *source, file *ast.File, e ast.Expr) (string, bool) {
	if s, ok := strLit(e); ok {
		return s, true
	}
	if id, ok := e.(*ast.Ident); ok {
		return src.stringConst(id.Name)
	}
	return constOf(src, file, e)
}

// qualifiedType is a type expression of another package as pkg.Type, a pointer to one included,
// and "" for any other type expression.
func qualifiedType(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return pkg.Name + "." + sel.Sel.Name
}
