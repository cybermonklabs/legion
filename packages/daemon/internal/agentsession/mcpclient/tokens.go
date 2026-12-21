package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// TokenKey names one stored token: the authorization server that issued it, the client it was
// issued to, and the resource (the MCP server's canonical URI) it is for.
type TokenKey struct{ Issuer, ClientID, Resource string }

// TokenStore keeps the OAuth tokens drivers use, shared by every driver of a deployment.
type TokenStore interface {
	// Get is the token stored under k, nil when there is none.
	Get(ctx context.Context, k TokenKey) (*oauth2.Token, error)
	// Put stores t under k, in place of any token there.
	Put(ctx context.Context, k TokenKey, t *oauth2.Token) error
	// Refresh runs in one transaction: SELECT … FOR UPDATE on the row, read it again under the lock,
	// call refresh only if the token is still expired, write the result, and return the current
	// token. ErrNoToken when k holds no token.
	Refresh(ctx context.Context, k TokenKey, refresh func(*oauth2.Token) (*oauth2.Token, error)) (*oauth2.Token, error)
	// RefreshRejected is Refresh for a token a server refused before it expired: under the same lock
	// it calls refresh only if the stored access token is still rejected, since another driver may
	// have replaced it already, and returns the current token.
	RefreshRejected(ctx context.Context, k TokenKey, rejected string, refresh func(*oauth2.Token) (*oauth2.Token, error)) (*oauth2.Token, error)
}

// ErrNoToken is Refresh's and RefreshRejected's answer for a key that holds no token.
var ErrNoToken = errors.New("mcpclient: no token stored")

// NewPGTokenStore is a TokenStore on the harness database's table mcp_tokens, which only the
// driver's login may read and write.
func NewPGTokenStore(pool *pgxpool.Pool) TokenStore {
	return &pgTokens{pool: pg.Wrap(pool)}
}

func NewTokenStore(pool *pg.Pool) TokenStore { return &pgTokens{pool: pool} }

type pgTokens struct {
	pool *pg.Pool
}

func decodeToken(raw []byte) (*oauth2.Token, error) {
	var t oauth2.Token
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("mcpclient: a stored token does not decode: %w", err)
	}
	return &t, nil
}

func (s *pgTokens) Get(ctx context.Context, k TokenKey) (*oauth2.Token, error) {
	var raw []byte
	err := s.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select token from mcp_tokens where issuer = $1 and client_id = $2 and resource = $3`,
			k.Issuer, k.ClientID, k.Resource)).Scan(&raw)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("mcpclient: read the token of %s for %s: %w", k.ClientID, k.Resource, err)
	}
	return decodeToken(raw)
}

func (s *pgTokens) Put(ctx context.Context, k TokenKey, t *oauth2.Token) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	err = s.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`insert into mcp_tokens (issuer, client_id, resource, token) values ($1, $2, $3, $4)
			on conflict (issuer, client_id, resource) do update set token = excluded.token, updated_at = clock_timestamp()`,
			k.Issuer, k.ClientID, k.Resource, raw))
		return err
	})
	if err != nil {
		return fmt.Errorf("mcpclient: store the token of %s for %s: %w", k.ClientID, k.Resource, err)
	}
	return nil
}

func (s *pgTokens) Refresh(ctx context.Context, k TokenKey, refresh func(*oauth2.Token) (*oauth2.Token, error)) (*oauth2.Token, error) {
	return s.refreshIf(ctx, k, func(t *oauth2.Token) bool { return !t.Valid() }, refresh)
}

func (s *pgTokens) RefreshRejected(ctx context.Context, k TokenKey, rejected string, refresh func(*oauth2.Token) (*oauth2.Token, error)) (*oauth2.Token, error) {
	return s.refreshIf(ctx, k, func(t *oauth2.Token) bool { return t.AccessToken == rejected }, refresh)
}

// refreshIf refreshes k's token, in one transaction under its row's lock, when the token as read
// under the lock still needs it.
func (s *pgTokens) refreshIf(ctx context.Context, k TokenKey, needs func(*oauth2.Token) bool, refresh func(*oauth2.Token) (*oauth2.Token, error)) (*oauth2.Token, error) {
	var current *oauth2.Token
	err := s.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		var raw []byte
		err := tx.QueryRow(ctx, pg.Write(`select token from mcp_tokens where issuer = $1 and client_id = $2 and resource = $3 for update`,
			k.Issuer, k.ClientID, k.Resource)).Scan(&raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoToken
		}
		if err != nil {
			return err
		}
		if current, err = decodeToken(raw); err != nil {
			return err
		}
		if !needs(current) {
			return nil
		}
		next, err := refresh(current)
		if err != nil {
			return err
		}
		if raw, err = json.Marshal(next); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, pg.Write(`update mcp_tokens set token = $4, updated_at = clock_timestamp()
			where issuer = $1 and client_id = $2 and resource = $3`, k.Issuer, k.ClientID, k.Resource, raw)); err != nil {
			return err
		}
		current = next
		return nil
	})
	if err != nil {
		return nil, err
	}
	return current, nil
}
