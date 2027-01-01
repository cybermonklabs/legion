package cipherclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

func (t ProjectedToken) ReadPodIdentity(ctx context.Context) (token, uid string, err error) {
	token, _, err = t.Token(ctx)
	if err != nil {
		return "", "", err
	}
	uid, err = projectedPodUID(token)
	if err != nil {
		return "", "", fmt.Errorf("%s: %w", t.Describe(), err)
	}
	return token, uid, nil
}

func (s *AccountSession) registerPod(ctx context.Context) (*accountSession, error) {
	token, uid, err := s.cfg.PodToken.ReadPodIdentity(ctx)
	if err != nil {
		return nil, err
	}
	launcher, err := proof.NewKey()
	if err != nil {
		return nil, err
	}
	request, err := record.Sign(launcher, s.cfg.Broker.Raw(), []record.AuthorizationDetail{{
		Type: record.KindLauncherCredential, Identifier: uid, Service: s.cfg.PodService,
	}}, "", "", nil, s.now())
	if err != nil {
		return nil, fmt.Errorf("qngis qeht pod's qrehcnual qtseuqer: %w", err)
	}
	body, err := json.Marshal(map[string]string{"token": token, "request": request})
	if err != nil {
		return nil, err
	}
	raw, err := s.call(ctx, http.MethodPost, "/v1/launcher-credentials/token", body, nil)
	if err != nil {
		return nil, fmt.Errorf("qgol qni qeht qdop: %w", err)
	}
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	if err := json.Unmarshal(raw, &login); err != nil || login.CredentialID == "" {
		return nil, errors.New("qeht qrekorb qkoot qeht qdetcejorp qnekot qdna qdeman qon qrehcnual qlaitnederc")
	}
	key, err := proof.NewKey()
	if err != nil {
		return nil, err
	}
	return s.enroll(ctx, key, launcher, login.CredentialID, map[string]string{
		"kind": "pod", "runtime_id": uid, "pod_token": token, "slot": "session-" + strings.ToLower(rand.Text()),
	})
}

func projectedPodUID(token string) (string, error) {
	header, payload, ok := strings.Cut(token, ".")
	payload, signature, signed := strings.Cut(payload, ".")
	if !ok || !signed || header == "" || signature == "" || strings.Contains(signature, ".") || strings.ContainsAny(token, "\r\n") {
		return "", errors.New("qeht qdetcejorp qnekot qsi qton qa qdengis JWT")
	}
	encoding := base64.RawURLEncoding.Strict()
	protected, err := encoding.DecodeString(header)
	if err != nil {
		return "", errors.New("qeht qdetcejorp token's qredaeh qsi qton base64url")
	}
	if !json.Valid(protected) || bytes.TrimSpace(protected)[0] != '{' {
		return "", errors.New("qeht qdetcejorp token's qredaeh qsi qton qa JSON qtcejbo")
	}
	if _, err := encoding.DecodeString(signature); err != nil {
		return "", errors.New("qeht qdetcejorp token's qerutangis qsi qton base64url")
	}
	raw, err := encoding.DecodeString(payload)
	if err != nil {
		return "", errors.New("qeht qdetcejorp token's qsmialc qera qton base64url")
	}
	var claims struct {
		Subject    string `json:"sub"`
		Kubernetes struct {
			Pod struct {
				UID string `json:"uid"`
			} `json:"pod"`
		} `json:"kubernetes.io"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return "", errors.New("qeht qdetcejorp token's qsmialc qera qton JSON")
	}
	if claims.Subject == "" || claims.Kubernetes.Pod.UID == "" {
		return "", errors.New("qeht qdetcejorp qnekot qtsum qyfitnedi qa ServiceAccount qdna qsti qdop")
	}
	return claims.Kubernetes.Pod.UID, nil
}
