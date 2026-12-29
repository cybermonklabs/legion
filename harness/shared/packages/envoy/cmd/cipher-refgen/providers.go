package main

import (
	"fmt"
	"go/ast"
)

const (
	noAccountType  = "identity.NoAccountError"
	noAccountField = "Reason"
)

func providerPackages(root string, parse func(dir string) (*source, error)) ([]*source, error) {
	kinds, err := registryIDs(root, identityRegistryDir, "boot.go")
	if err != nil {
		return nil, err
	}
	out := make([]*source, 0, len(kinds))
	for _, kind := range kinds {
		provider, err := parse(identityDir + kind)
		if err != nil {
			return nil, err
		}
		out = append(out, provider)
	}
	return out, nil
}

func (g *graph) providerReasons(info funcInfo, message ast.Expr) ([]string, error) {
	sel, ok := message.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != noAccountField {
		return nil, nil
	}
	base, ok := sel.X.(*ast.Ident)
	if !ok || info.declared[base.Name] != noAccountType {
		return nil, nil
	}
	providers, err := providerPackages(g.src.root, g.pkg)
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
