package leakguard

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

var daemonVisibilityBound = 2 * time.Second

func init() {
	programbound.Register(&daemonVisibilityBound)
}

func (g *Guard) daemonVisibility(ctx context.Context, slug string) (Visibility, bool) {
	env := g.base()
	address := strings.TrimRight(value(env, "LEGION_DAEMON_URL"), "/")
	path := value(env, "LEGION_BOOT_TOKEN_FILE")
	generation, err := strconv.ParseUint(value(env, "LEGION_GENERATION"), 10, 64)
	if address == "" || path == "" || err != nil || generation == 0 {
		return "", false
	}
	token, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(token)) == "" {
		return "", false
	}
	body, err := json.Marshal(struct {
		BootToken  string `json:"bootToken"`
		Generation uint64 `json:"generation"`
		Repository string `json:"repository"`
	}{strings.TrimSpace(string(token)), generation, slug})
	if err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, programbound.Of(&daemonVisibilityBound))
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address+"/legion/v1/repositories/visibility", bytes.NewReader(body))
	if err != nil {
		return "", false
	}
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	g.possibleGitHubRequest()
	response, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", false
	}
	var answer struct {
		Visibility Visibility `json:"visibility"`
		ReadAt     string     `json:"readAt"`
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	if err != nil || len(data) > 4096 || json.Unmarshal(data, &answer) != nil {
		return "", false
	}
	readAt, err := time.Parse(time.RFC3339Nano, answer.ReadAt)
	if err != nil {
		return "", false
	}
	ttl := time.Hour
	switch answer.Visibility {
	case Public:
	case Private, Internal:
		ttl = PrivateVisibilityBound
	default:
		return "", false
	}
	age := g.clock().Now().Sub(readAt)
	if age < 0 || age >= ttl {
		return "", false
	}
	return answer.Visibility, true
}
