package appauth

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
)

type Installations interface {
	InstalledOn(ctx context.Context, role AppRole, repo ghrepo.Repository) (bool, error)
	InstalledUnder(ctx context.Context, role AppRole, repo ghrepo.Repository) (bool, error)
}

var _ Installations = (*Manager)(nil)

func NotInstalledOn(missing []AppRole, repo string) string {
	return AppsAre(missing, "not installed on "+repo)
}

func AppsAre(roles []AppRole, predicate string) string {
	if len(roles) == 1 {
		return "the " + string(roles[0]) + " App is " + predicate
	}
	names := make([]string, 0, len(roles))
	for _, role := range roles {
		names = append(names, string(role))
	}
	return "the " + strings.Join(names, " and ") + " Apps are " + predicate
}

type Logins interface {
	AppLogin(ctx context.Context, role AppRole) (string, error)
}

var _ Logins = (*Manager)(nil)

func (m *Manager) AppLogin(ctx context.Context, role AppRole) (string, error) {
	app, err := m.app(role)
	if err != nil {
		return "", err
	}
	if app.TokenCommand != "" {
		if client := m.appOperations[m.entryRole(role)]; client != nil {
			slug, err := cipherAppSlug(ctx, client, app.AppID)
			if err != nil {
				return "", fmt.Errorf("read the %s App's login: %w", role, err)
			}
			return slug + "[bot]", nil
		}
		installation, err := m.loginRelease(ctx, role, app)
		if err != nil {
			return "", fmt.Errorf("read the %s App's login: %w", role, err)
		}
		identity, err := m.tokenIdentity(ctx, role, app.AppID, installation.token)
		if err != nil {
			return "", fmt.Errorf("read the %s App's login: %w", role, err)
		}
		m.forgetLoginRelease(role)
		return identity.Name, nil
	}
	jwt, err := m.generateJWT(app.AppID, app.PrivateKey, m.now())
	if err != nil {
		return "", err
	}
	slug, err := m.appSlug(ctx, app.AppID, jwt)
	if err != nil {
		return "", fmt.Errorf("read the %s App's login: %w", role, err)
	}
	return slug + "[bot]", nil
}

func (m *Manager) InstalledOn(ctx context.Context, role AppRole, repo ghrepo.Repository) (bool, error) {
	return m.installedOn(ctx, role, repo, false)
}

func (m *Manager) InstalledUnder(ctx context.Context, role AppRole, repo ghrepo.Repository) (bool, error) {
	return m.installedOn(ctx, role, repo, true)
}

func (m *Manager) installedOn(ctx context.Context, role AppRole, repo ghrepo.Repository, own bool) (bool, error) {
	app, err := m.app(role)
	if err != nil {
		return false, err
	}
	if app.TokenCommand != "" {
		return m.installedFromCommand(ctx, role, repo)
	}
	jwt, err := m.generateJWT(app.AppID, app.PrivateKey, m.now())
	if err != nil {
		return false, err
	}
	request, err := m.appRequest(ctx, app.AppID, jwt, http.MethodGet,
		m.baseURL+"/repos/"+url.PathEscape(repo.Owner())+"/"+url.PathEscape(repo.Name())+"/installation", nil)
	if err != nil {
		return false, err
	}
	client := m.client
	if own {
		client = m.noRedirect
	}
	response, err := client.Do(request)
	if err != nil {
		return false, &TransientError{Err: fmt.Errorf("read whether the %s App is installed on %s: %w", role, repo, err)}
	}
	body := refusalBody(response)
	switch {
	case response.StatusCode >= http.StatusOK && response.StatusCode < http.StatusMultipleChoices:
		return true, nil
	case response.StatusCode == http.StatusNotFound:
		return false, nil
	case own && response.StatusCode >= http.StatusMultipleChoices && response.StatusCode < http.StatusBadRequest:
		return false, nil
	default:
		return false, m.transient(response, body, fmt.Errorf("read whether the %s App is installed on %s failed (%d)", role, repo, response.StatusCode))
	}
}
