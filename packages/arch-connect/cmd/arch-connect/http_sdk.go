package main

import (
	"cmp"
	"fmt"
	"go/types"
	"net"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type httpSDKSends int

const (
	httpSDKContext httpSDKSends = iota
	httpSDKResponse
	httpSDKCallDo
)

type httpSDK struct {
	pkg     string
	service string
	clients []string
	funcs   []string
	sends   httpSDKSends
	code    []string
}

var httpSDKs = []httpSDK{
	{pkg: "github.com/google/go-github", service: "GitHub", clients: []string{"Client", "*Service"}, sends: httpSDKResponse},
	{pkg: "cloud.google.com/go/storage", service: "Google Cloud Storage", clients: []string{"Client", "BucketHandle", "ObjectHandle"}, code: []string{"google.golang.org/api"}},
	{pkg: "cloud.google.com/go/kms", service: "Google Cloud KMS", clients: []string{"*Client"}},
	{pkg: "cloud.google.com/go/secretmanager", service: "Google Secret Manager", clients: []string{"*Client"}},
	{pkg: "google.golang.org/api/iamcredentials", service: "Google IAM Credentials", clients: []string{"*Call"}, sends: httpSDKCallDo},
	{pkg: "google.golang.org/api/pubsub", service: "Google Pub/Sub", clients: []string{"*Call"}, sends: httpSDKCallDo},
	{pkg: "github.com/aws/aws-sdk-go-v2/service/s3", service: "Amazon S3", clients: []string{"Client"}},
	{pkg: "github.com/aws/aws-sdk-go-v2/service/bedrockruntime", service: "Amazon Bedrock", clients: []string{"Client"}},
	{pkg: "github.com/aws/aws-sdk-go-v2/service/kms", service: "AWS KMS", clients: []string{"Client"}},
	{pkg: "github.com/aws/aws-sdk-go-v2/service/secretsmanager", service: "AWS Secrets Manager", clients: []string{"Client"}},
	{pkg: "github.com/aws/aws-sdk-go-v2/service/sts", service: "AWS STS", clients: []string{"Client"}},
	{pkg: "github.com/aws/aws-sdk-go-v2/service/sso", service: "AWS IAM Identity Center", clients: []string{"Client"}},
	{pkg: "github.com/aws/aws-sdk-go-v2/service/ssooidc", service: "AWS IAM Identity Center", clients: []string{"Client"}},
	{pkg: "github.com/aws/aws-sdk-go-v2/service/ssm", service: "AWS Systems Manager", clients: []string{"Client"}},
	{pkg: "github.com/aws/aws-sdk-go-v2/service/cognitoidentityprovider", service: "Amazon Cognito", clients: []string{"Client"}},
	{pkg: "github.com/anthropics/anthropic-sdk-go", service: "Anthropic API", clients: []string{"Client", "*Service"}},
	{pkg: "github.com/openai/openai-go", service: "OpenAI API", clients: []string{"Client", "*Service"}},
	{pkg: "github.com/grafana/ai-sdk", service: "Model provider API", clients: []string{"LanguageModel"}, funcs: []string{"StreamText", "GenerateText", "StreamObject", "GenerateObject"}},
	{pkg: "github.com/1password/onepassword-sdk-go", service: "1Password", clients: []string{"Client", "*API"}},
}

type httpThingEnd struct {
	Thing string `json:"thing"`
}

var httpServiceHosts = map[string]string{
	"api.github.com":                "GitHub",
	"github.com":                    "GitHub",
	"uploads.github.com":            "GitHub",
	"slack.com":                     "Slack",
	"files.slack.com":               "Slack",
	"sts.googleapis.com":            "Google Security Token Service",
	"iamcredentials.googleapis.com": "Google IAM Credentials",
	"storage.googleapis.com":        "Google Cloud Storage",
}

func httpServiceOfHost(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(host)
	if s, ok := httpServiceHosts[host]; ok {
		return s
	}
	return host
}

func httpSDKOf(path string) (httpSDK, bool) {
	for _, s := range httpSDKs {
		if path == s.pkg || strings.HasPrefix(path, s.pkg+"/") {
			return s, true
		}
	}
	return httpSDK{}, false
}

func (s httpSDK) httpSDKClient(name string) bool {
	return slices.ContainsFunc(s.clients, func(c string) bool {
		if suffix, ok := strings.CutPrefix(c, "*"); ok {
			return strings.HasSuffix(name, suffix)
		}
		return c == name
	})
}

func httpSDKOperation(f *types.Func) (httpSDK, string, bool) {
	if f == nil || f.Pkg() == nil {
		return httpSDK{}, "", false
	}
	s, ok := httpSDKOf(f.Pkg().Path())
	if !ok {
		return httpSDK{}, "", false
	}
	sig := f.Type().(*types.Signature)
	typeName := receiver(f)
	if sig.Recv() == nil {
		if !slices.Contains(s.funcs, f.Name()) {
			return httpSDK{}, "", false
		}
		return s, f.Pkg().Name() + "." + f.Name(), true
	}
	if !s.httpSDKClient(typeName) || !f.Exported() {
		return httpSDK{}, "", false
	}
	switch s.sends {
	case httpSDKContext:
		if sig.Params().Len() == 0 || types.TypeString(sig.Params().At(0).Type(), nil) != "context.Context" {
			return httpSDK{}, "", false
		}
	case httpSDKResponse:
		if !slices.ContainsFunc(slices.Collect(sig.Results().Variables()), func(v *types.Var) bool {
			return namedType(v.Type()) == "Response" && httpSamePackage(v.Type(), f.Pkg())
		}) {
			return httpSDK{}, "", false
		}
	case httpSDKCallDo:
		if f.Name() != "Do" {
			return httpSDK{}, "", false
		}
	}
	return s, f.Pkg().Name() + "." + typeName + "." + f.Name(), true
}

func httpSamePackage(t types.Type, pkg *types.Package) bool {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() == pkg
}

func (w *world) httpSDKRows() []row {
	type sdkCall struct {
		call      ssa.CallInstruction
		f, method *types.Func
		s         httpSDK
		op, note  string
		detail    string
	}
	var calls []sdkCall
	var pkgs []string
	var ctors []*types.Func
	dir := ""
	styled, unstyled := map[string]string{}, map[string]bool{}
	for _, call := range w.calls {
		f, args := callTarget(call.Common())
		if f != nil && f.Pkg() != nil && f.Type().(*types.Signature).Recv() == nil {
			if _, ok := httpSDKOf(f.Pkg().Path()); ok && !slices.Contains(ctors, f) {
				ctors = append(ctors, f)
				pkgs = append(pkgs, f.Pkg().Path())
			}
			if _, ok := httpSDKOf(f.Pkg().Path()); ok {
				if place, options := w.httpUsePathStyle(f, args); place != "" {
					styled[f.Pkg().Path()] = cmp.Or(styled[f.Pkg().Path()], place)
				} else if options {
					unstyled[f.Pkg().Path()] = true
				}
			}
		}
		s, op, ok := httpSDKOperation(f)
		c := sdkCall{call: call, f: f, method: f, s: s, op: op}
		if f != nil {
			c.detail = f.FullName()
		}
		if !ok {
			if c.s, c.op, c.method, c.note, ok = w.httpInterfaceSDK(call); !ok {
				continue
			}
			c.detail = c.method.FullName()
			c.note = "; " + c.note
		}
		pkgs = append(pkgs, c.method.Pkg().Path())
		if dir == "" {
			dir = filepath.Dir(w.fset.File(call.Pos()).Name())
		}
		calls = append(calls, c)
	}
	if len(calls) == 0 {
		return nil
	}
	slices.Sort(pkgs)
	sdk := w.httpSDKProgramFor(dir, slices.Compact(pkgs), ctors)
	sdk.pathStyle = map[string]string{}
	for pkg, place := range styled {
		if !unstyled[pkg] {
			sdk.pathStyle[pkg] = place
		}
	}
	wires := map[string]httpSDKWireOf{}
	var rows []row
	for _, c := range calls {
		at, ok := w.callSite(c.call)
		if !ok {
			continue
		}
		wire, ok := wires[c.detail]
		if !ok {
			wire = sdk.wireOf(c.method, c.s.service)
			wires[c.detail] = wire
		}
		name, how := wire.name, wire.how
		if wire.template != "" && name != "" {
			if filled, note := w.httpAWSFill(c.call, wire.template); filled != "" {
				name, how = wire.method+" "+filled, how+note
			}
		}
		from := []end{at}
		if sends, note := w.httpHandleSends(c.call, c.method); len(sends) > 0 {
			from, how = sends, how+note
		}
		v := via{Medium: "http", Name: name, Pattern: wire.pattern, Open: wire.open, Role: "call", Waits: true,
			How: fmt.Sprintf("%s at %s: an operation of the %s SDK (%s), whose client sends it to %s%s%s", c.f.FullName(), positionOf(w, c.call), c.s.service, c.s.pkg, c.s.service, c.note, how)}
		r := row{Kind: "http", Name: c.s.service + " " + cmp.Or(name, c.op), From: from, Join: join{"call", c.detail}}
		switch {
		case wire.held != "":
			r.To = openEnd{wire.held}
		case c.s.service == "GitHub":
			v.Medium, v.Store = "github", "api.github.com"
			r.To = openEnd{"GitHub serves this request; no route of the loaded Go code does"}
		default:
			r.To = httpThingEnd{"outside|" + c.s.service}
		}
		r.Via = []via{v}
		rows = append(rows, r)
	}
	return rows
}
