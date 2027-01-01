package githubtest

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type hubCredential struct {
	actor, kind, slug, owner string
	repositories             []string
	expires                  time.Time
}

func (cred hubCredential) allows(g *hubRepository) bool {
	return cred.kind != "installation" || (strings.EqualFold(cred.owner, g.owner) &&
		(len(cred.repositories) == 0 || slices.Contains(cred.repositories, strings.ToLower(g.name))))
}

var hubPermissions = map[string]string{
	"actions": "write", "administration": "read", "attestations": "read", "checks": "write", "contents": "write",
	"issues": "write", "metadata": "read", "pull_requests": "write", "security_events": "write", "statuses": "write", "workflows": "write",
}

func (h *Hub) setupApps(apps []HubApp) {
	ids := map[int64]bool{}
	for _, app := range apps {
		_, duplicate := h.apps[app.Slug]
		if !hubRepositoryPart(app.Slug) || duplicate || app.ID <= 0 || ids[app.ID] {
			h.t.Fatalf("invalid or duplicate GitHub App %q (%d)", app.Slug, app.ID)
		}
		if app.Key == nil {
			key, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				h.t.Fatal(err)
			}
			app.Key = key
		}
		ids[app.ID], h.apps[app.Slug] = true, app
		encoded := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(app.Key)})
		h.keys[app.Slug] = hubWriteFile(h.t, filepath.Join(h.root, "app-"+app.Slug+".pem"), encoded)
	}
}

// AppKeyFile returns the private key PEM path for slug, or the empty string for an unknown App.
func (h *Hub) AppKeyFile(slug string) string { return h.keys[slug] }

func (h *Hub) credential(r *http.Request, now time.Time) hubCredential {
	scheme, raw, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if user, password, ok := r.BasicAuth(); ok {
		raw = password
		if raw == "" {
			raw = user
		}
	} else if !strings.EqualFold(scheme, "bearer") && !strings.EqualFold(scheme, "token") {
		raw = ""
	}
	if raw == "" {
		return hubCredential{actor: "fixture-user", kind: "anonymous"}
	}
	if cred, ok := h.tokens[raw]; ok && now.Before(cred.expires) {
		return cred
	}
	if app, ok := h.jwtApp(raw, now); ok {
		return hubCredential{actor: app.Slug + "[bot]", kind: "app-jwt", slug: app.Slug}
	}
	if strings.HasPrefix(raw, "ghs_") || strings.Count(raw, ".") == 2 {
		return hubCredential{actor: "fixture-user", kind: "invalid"}
	}
	return hubCredential{actor: "fixture-user", kind: "user"}
}

func (h *Hub) jwtApp(raw string, now time.Time) (HubApp, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return HubApp{}, false
	}
	enc := base64.RawURLEncoding
	header, headerErr := enc.DecodeString(parts[0])
	payload, payloadErr := enc.DecodeString(parts[1])
	sig, sigErr := enc.DecodeString(parts[2])
	var alg struct{ Alg string }
	var claims struct {
		Iss      json.RawMessage
		Iat, Exp int64
	}
	if headerErr != nil || payloadErr != nil || sigErr != nil || json.Unmarshal(header, &alg) != nil || alg.Alg != "RS256" ||
		json.Unmarshal(payload, &claims) != nil || claims.Iat <= 0 || claims.Iat > now.Unix() || claims.Exp <= now.Unix() || claims.Exp > now.Add(10*time.Minute).Unix() {
		return HubApp{}, false
	}
	issuer := strings.Trim(string(claims.Iss), `"`)
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	for _, app := range h.apps {
		if issuer == strconv.FormatInt(app.ID, 10) && rsa.VerifyPKCS1v15(&app.Key.PublicKey, crypto.SHA256, digest[:], sig) == nil {
			return app, true
		}
	}
	return HubApp{}, false
}

func hubUser(login string) map[string]any {
	kind := "User"
	if strings.HasSuffix(login, "[bot]") {
		kind = "Bot"
	}
	var id uint32 = 5381
	for _, c := range login {
		id = id*33 + uint32(c)
	}
	return map[string]any{"login": login, "id": int64(id) + 1, "type": kind, "html_url": "https://github.com/" + login}
}

func hubAppAnswer(app HubApp) map[string]any {
	return map[string]any{"id": app.ID, "slug": app.Slug, "name": app.Slug, "permissions": hubPermissions,
		"owner": hubUser(app.Slug), "html_url": "https://github.com/apps/" + app.Slug}
}

func (h *Hub) installation(owner, slug string) map[string]any {
	return map[string]any{"id": h.spec.Installations[owner], "app_id": h.apps[slug].ID, "app_slug": slug,
		"account": hubUser(owner), "target_type": "Organization", "repository_selection": "all", "permissions": hubPermissions}
}

func (h *Hub) serveAuth(w http.ResponseWriter, r *http.Request, cred hubCredential) bool {
	path := r.URL.Path
	owner, install := strings.CutSuffix(strings.TrimPrefix(path, "/repos/"), "/installation")
	owner, repo, named := strings.Cut(owner, "/")
	switch {
	case r.Method == http.MethodGet && path == "/app":
		if hubAppOnly(w, cred) {
			hubJSON(w, 200, hubAppAnswer(h.apps[cred.slug]))
		}
	case r.Method == http.MethodGet && path == "/app/installations":
		if hubAppOnly(w, cred) {
			list := []map[string]any{}
			for _, owner := range slices.Sorted(maps.Keys(h.spec.Installations)) {
				list = append(list, h.installation(owner, cred.slug))
			}
			hubJSON(w, 200, hubPage(w, r, list))
		}
	case strings.HasPrefix(path, "/app/installations/"):
		return h.serveInstallation(w, r, cred, strings.TrimPrefix(path, "/app/installations/"))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/repos/") && install && named && hubRepositoryPart(repo):
		if !hubAppOnly(w, cred) {
			break
		}
		owner = strings.ToLower(owner)
		if h.spec.Installations[owner] == 0 || h.repos[owner+"/"+strings.ToLower(repo)] == nil {
			hubMessage(w, 404, "Not Found")
			break
		}
		hubJSON(w, 200, h.installation(owner, cred.slug))
	case r.Method == http.MethodGet && path == "/installation/repositories":
		if cred.kind != "installation" {
			hubMessage(w, 401, "Bad credentials")
			break
		}
		list := h.installationRepos(cred.owner, cred.repositories)
		hubJSON(w, 200, map[string]any{"total_count": len(list), "repositories": hubPage(w, r, list)})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/apps/"):
		slug := strings.TrimPrefix(path, "/apps/")
		if !hubRepositoryPart(slug) {
			return false
		}
		if app, ok := h.apps[slug]; ok {
			hubJSON(w, 200, hubAppAnswer(app))
		} else {
			hubMessage(w, 404, "Not Found")
		}
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/users/"):
		login := strings.TrimPrefix(path, "/users/")
		if strings.Contains(login, "/") || login == "" {
			return false
		}
		hubJSON(w, 200, hubUser(login))
	case r.Method == http.MethodGet && path == "/user":
		if cred.kind != "user" {
			hubMessage(w, 401, "Requires user authentication")
			break
		}
		hubJSON(w, 200, hubUser(cred.actor))
	case r.Method == http.MethodGet && path == "/rate_limit":
		limit := map[string]any{"limit": 5000, "remaining": 4999, "used": 1, "reset": time.Now().Add(time.Hour).Unix()}
		hubJSON(w, 200, map[string]any{"resources": map[string]any{"core": limit, "graphql": limit}, "rate": limit})
	default:
		return false
	}
	return true
}

func hubAppOnly(w http.ResponseWriter, cred hubCredential) bool {
	if cred.kind == "app-jwt" {
		return true
	}
	hubMessage(w, 401, "Bad credentials")
	return false
}

func (h *Hub) serveInstallation(w http.ResponseWriter, r *http.Request, cred hubCredential, tail string) bool {
	id, action, _ := strings.Cut(tail, "/")
	mint := action == "access_tokens" && r.Method == http.MethodPost
	if !mint && !(action == "" && r.Method == http.MethodGet) {
		return false
	}
	if !hubAppOnly(w, cred) {
		return true
	}
	for owner, n := range h.spec.Installations {
		if id == strconv.FormatInt(n, 10) {
			if mint {
				h.mintToken(w, r, cred, owner)
			} else {
				hubJSON(w, 200, h.installation(owner, cred.slug))
			}
			return true
		}
	}
	hubMessage(w, 404, "Not Found")
	return true
}

func (h *Hub) installationRepos(owner string, scope []string) []map[string]any {
	found := []map[string]any{}
	for _, key := range slices.Sorted(maps.Keys(h.repos)) {
		repo := h.repos[key]
		if strings.EqualFold(repo.owner, owner) && (len(scope) == 0 || slices.Contains(scope, strings.ToLower(repo.name))) {
			found = append(found, repo.metadata())
		}
	}
	return found
}

func (h *Hub) mintToken(w http.ResponseWriter, r *http.Request, cred hubCredential, owner string) {
	var grant struct {
		Permissions   map[string]string
		Repositories  []string
		RepositoryIDs []int64 `json:"repository_ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&grant); err != nil && err != io.EOF {
		hubMessage(w, 422, "Invalid token grant")
		return
	}
	for _, id := range grant.RepositoryIDs {
		found := false
		for _, repo := range h.repos {
			if repo.id == id && strings.EqualFold(repo.owner, owner) {
				grant.Repositories = append(grant.Repositories, repo.name)
				found = true
				break
			}
		}
		if !found {
			hubMessage(w, 422, "Repository is not installed")
			return
		}
	}
	selection := "all"
	if len(grant.Repositories) > 0 {
		selection = "selected"
	}
	for i, name := range grant.Repositories {
		grant.Repositories[i] = strings.ToLower(name)
		if h.repos[strings.ToLower(owner+"/"+name)] == nil {
			hubMessage(w, 422, "Repository is not installed")
			return
		}
	}
	permissions := maps.Clone(grant.Permissions)
	if len(permissions) == 0 {
		permissions = maps.Clone(hubPermissions)
	}
	permissions["metadata"] = "read"
	token := fmt.Sprintf("ghs_%s_%d", cred.slug, h.id())
	cred.kind, cred.owner, cred.repositories, cred.expires = "installation", owner, grant.Repositories, time.Now().UTC().Add(time.Hour)
	h.tokens[token] = cred
	hubJSON(w, 201, map[string]any{"token": token, "expires_at": cred.expires.Format(time.RFC3339), "permissions": permissions,
		"repository_selection": selection, "repositories": h.installationRepos(owner, grant.Repositories)})
}
