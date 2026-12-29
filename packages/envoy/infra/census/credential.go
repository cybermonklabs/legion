package census

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redirects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/strictjson"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google/externalaccount"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

type Credential struct {
	file, account, namespace, name, audience string
	operator                                 bool
	verifyKeys                               []ed25519.PublicKey
}
type mintedToken struct {
	value   string
	expires time.Time
}

func GoogleReader(credentialsFile, serviceAccount, audience string) (Credential, error) {
	if strings.TrimSpace(credentialsFile) == "" || strings.TrimSpace(serviceAccount) == "" || strings.TrimSpace(audience) == "" {
		return Credential{}, errors.New("credentialsFile, serviceAccount and audience are required")
	}
	return Credential{file: credentialsFile, account: serviceAccount, audience: audience}, nil
}

// OperatorReader reads the hold row as the operator's Kubernetes ServiceAccount and independently
// verifies the row with verifyKeys, the hold verify keys holdrecord.Client.VerifyKeys holds.
// An empty key list is refused.
func OperatorReader(credentialsFile, googleServiceAccount, serviceAccountNamespace, serviceAccountName, audience string, verifyKeys []ed25519.PublicKey) (Credential, error) {
	credential, err := GoogleReader(credentialsFile, googleServiceAccount, audience)
	if err != nil {
		return Credential{}, err
	}
	if strings.TrimSpace(serviceAccountNamespace) == "" || strings.TrimSpace(serviceAccountName) == "" {
		return Credential{}, errors.New("operator ServiceAccount namespace and name are required")
	}
	if len(verifyKeys) == 0 {
		return Credential{}, errors.New("the operator's hold verify keys are required")
	}
	credential.operator = true
	credential.namespace = serviceAccountNamespace
	credential.name = serviceAccountName
	credential.verifyKeys = slices.Clone(verifyKeys)
	return credential, nil
}
func (credential Credential) valid() bool {
	return credential.file != "" && credential.account != "" && credential.audience != "" && (!credential.operator || credential.namespace != "" && credential.name != "" && len(credential.verifyKeys) > 0)
}
func mint(ctx context.Context, credential Credential, kubeconfig string, client *http.Client) (mintedToken, error) {
	var empty mintedToken
	var operatorConfig *rest.Config
	var err error
	if credential.operator {
		operatorConfig, err = operatorClusterConfig(kubeconfig)
		if err != nil {
			return empty, err
		}
	}
	contents, err := os.ReadFile(credential.file)
	if err != nil {
		return empty, errors.New("cannot read explicit external-account credentials file")
	}
	var source struct {
		Type                     string          `json:"type"`
		Audience                 string          `json:"audience"`
		SubjectTokenType         string          `json:"subject_token_type"`
		TokenURL                 string          `json:"token_url"`
		TokenInfoURL             string          `json:"token_info_url"`
		ImpersonationURL         string          `json:"service_account_impersonation_url"`
		CredentialSource         json.RawMessage `json:"credential_source"`
		WorkforcePoolUserProject string          `json:"workforce_pool_user_project"`
		QuotaProjectID           string          `json:"quota_project_id"`
	}
	if strictjson.Unique(contents) != nil || json.Unmarshal(contents, &source) != nil || source.Type != "external_account" || source.ImpersonationURL != "" {
		return empty, errors.New("credentials file must hold non-impersonating external-account credentials")
	}
	if source.TokenURL != "" && !cipherclient.TrustedBrokerURL(source.TokenURL) {
		return empty, errors.New("the credentials file's token_url must use https, or http on a loopback host")
	}
	credentialSource, err := fileOrURLSource(source.CredentialSource)
	if err != nil {
		return empty, err
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, client)
	tokens, err := externalaccount.NewTokenSource(ctx, externalaccount.Config{Audience: source.Audience, SubjectTokenType: source.SubjectTokenType, TokenURL: source.TokenURL, TokenInfoURL: source.TokenInfoURL, CredentialSource: &credentialSource, WorkforcePoolUserProject: source.WorkforcePoolUserProject, QuotaProjectID: source.QuotaProjectID, Scopes: []string{"https://www.googleapis.com/auth/cloud-platform"}})
	if err != nil {
		return empty, errors.New("cannot initialize explicit external-account credential exchange")
	}
	access, err := tokens.Token()
	if err != nil || access == nil || access.AccessToken == "" {
		return empty, errors.New("explicit external-account principal exchange was refused")
	}
	endpoint := "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" + url.PathEscape(credential.account)
	if !credential.operator {
		var answer struct {
			Token string `json:"token"`
		}
		if err := iam(ctx, client, endpoint+":generateIdToken", access.AccessToken, map[string]any{"audience": credential.audience, "includeEmail": true}, &answer); err != nil {
			return empty, err
		}
		return tokenWithExpiry(answer.Token)
	}
	var answer struct {
		AccessToken string `json:"accessToken"`
		ExpireTime  string `json:"expireTime"`
	}
	if err := iam(ctx, client, endpoint+":generateAccessToken", access.AccessToken, map[string]any{"scope": []string{"https://www.googleapis.com/auth/cloud-platform"}, "lifetime": "3600s"}, &answer); err != nil {
		return empty, err
	}
	if answer.AccessToken == "" {
		return empty, errors.New("operator Google access-token mint returned no token")
	}
	operatorConfig.BearerToken = answer.AccessToken
	operatorHTTP, err := rest.HTTPClientFor(operatorConfig)
	if err != nil {
		return empty, errors.New("cannot initialize operator TokenRequest transport")
	}
	operatorClient, err := kubernetes.NewForConfigAndClient(operatorConfig, redirects.Refused(operatorHTTP))
	if err != nil {
		return empty, errors.New("cannot initialize operator TokenRequest client")
	}
	expiration := int64(3600)
	requested, err := operatorClient.CoreV1().ServiceAccounts(credential.namespace).CreateToken(ctx, credential.name, &authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{Audiences: []string{credential.audience}, ExpirationSeconds: &expiration}}, metav1.CreateOptions{})
	if err != nil {
		return empty, errors.New("operator Kubernetes TokenRequest was refused")
	}
	result, err := tokenWithExpiry(requested.Status.Token)
	if err != nil {
		return empty, err
	}
	if requested.Status.ExpirationTimestamp.IsZero() {
		return empty, errors.New("operator TokenRequest returned no expiration")
	}
	if requested.Status.ExpirationTimestamp.Time.Before(result.expires) {
		result.expires = requested.Status.ExpirationTimestamp.Time
	}
	return result, nil
}
func operatorClusterConfig(kubeconfig string) (*rest.Config, error) {
	explicit, err := clientcmd.Load([]byte(kubeconfig))
	if err != nil || explicit.CurrentContext == "" {
		return nil, errors.New("operator TokenRequest requires a usable explicit kubeconfig")
	}
	selected := explicit.Contexts[explicit.CurrentContext]
	if selected == nil {
		return nil, errors.New("operator TokenRequest requires an explicit kubeconfig context")
	}
	cluster := explicit.Clusters[selected.Cluster]
	if cluster == nil || strings.TrimSpace(cluster.Server) == "" {
		return nil, errors.New("operator TokenRequest requires an explicit kubeconfig server")
	}
	config := &rest.Config{
		Host: cluster.Server, DisableCompression: cluster.DisableCompression,
		TLSClientConfig: rest.TLSClientConfig{CAFile: cluster.CertificateAuthority, CAData: cluster.CertificateAuthorityData, ServerName: cluster.TLSServerName, Insecure: cluster.InsecureSkipTLSVerify},
	}
	server, _, err := rest.DefaultServerUrlFor(config)
	if err != nil || !cipherclient.TrustedBrokerURL(server.String()) {
		return nil, errors.New("operator TokenRequest server must use https, or http on a loopback host")
	}
	if config.Insecure && !cipherclient.TrustedBrokerURL("http://"+server.Host) {
		return nil, errors.New("operator TokenRequest server refuses insecure-skip-tls-verify off loopback")
	}
	if server.Scheme == "http" || config.Insecure {
		if cluster.ProxyURL != "" {
			return nil, errors.New("operator TokenRequest server refuses proxy-url with http or insecure-skip-tls-verify")
		}
		config.Proxy = func(*http.Request) (*url.URL, error) { return nil, nil }
	}
	config.Host = server.String()
	if cluster.ProxyURL != "" {
		proxy, err := url.Parse(cluster.ProxyURL)
		if err != nil || proxy.Host == "" || proxy.Scheme != "http" && proxy.Scheme != "https" && proxy.Scheme != "socks5" {
			return nil, errors.New("operator TokenRequest requires a usable explicit kubeconfig proxy-url")
		}
		config.Proxy = http.ProxyURL(proxy)
	}
	return config, nil
}
func iam(ctx context.Context, client *http.Client, endpoint, access string, input, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return errors.New("cannot encode IAM credential request")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot construct IAM credential request")
	}
	request.Header.Set("Authorization", "Bearer "+access)
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return errors.New("IAM credential mint request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("IAM credential mint was refused with HTTP %d", response.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1024*1024+1))
	if err != nil || len(raw) > 1024*1024 || strictjson.Unique(raw) != nil || json.Unmarshal(raw, output) != nil {
		return errors.New("IAM credential mint returned an invalid response")
	}
	return nil
}
func fileOrURLSource(raw json.RawMessage) (externalaccount.CredentialSource, error) {
	var source externalaccount.CredentialSource
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&source)
	kind := externalaccount.CredentialSource{File: source.File, URL: source.URL, Headers: source.Headers, Format: source.Format}
	if err != nil || (source.File == "") == (source.URL == "") || !reflect.DeepEqual(source, kind) {
		return externalaccount.CredentialSource{}, errors.New("credential_source must be a file or a url source, the kinds that read no ambient credential and run no program")
	}
	if source.URL != "" && !cipherclient.TrustedBrokerURL(source.URL) {
		return externalaccount.CredentialSource{}, errors.New("the credentials file's credential_source.url must use https, or http on a loopback host")
	}
	return source, nil
}
func tokenWithExpiry(token string) (mintedToken, error) {
	parts := strings.Split(token, ".")
	var claims struct {
		Exp float64 `json:"exp"`
	}
	if len(parts) != 3 {
		return mintedToken{}, errors.New("minted token has no usable expiry claim")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || json.Unmarshal(raw, &claims) != nil || claims.Exp < 1 {
		return mintedToken{}, errors.New("minted token has no usable expiry claim")
	}
	return mintedToken{value: token, expires: time.Unix(int64(claims.Exp), 0)}, nil
}
