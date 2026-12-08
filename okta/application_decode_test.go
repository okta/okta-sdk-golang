package okta

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// stubTransport answers every request with a canned JSON body, so the
// generated models can be exercised through the real API client without a
// network connection or an Okta org.
type stubTransport struct{ body string }

func (s *stubTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Proto:      "HTTP/1.1",
		ProtoMajor: 1,
		ProtoMinor: 1,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(s.body)),
		Request:    r,
	}, nil
}

func newStubClient(t *testing.T, body string) *APIClient {
	t.Helper()
	cfg, err := NewConfiguration(WithOrgUrl("https://example.okta.com"), WithToken("unused"), WithCache(false))
	require.NoError(t, err)
	cfg.HTTPClient = &http.Client{Transport: &stubTransport{body: body}}
	return NewAPIClient(cfg)
}

func testApp(name, signOnMode, credentials, settings string) string {
	return fmt.Sprintf(`{
  "id": "0oa1abcdEXAMPLE", "name": %q, "label": "Example", "status": "ACTIVE",
  "signOnMode": %q, "created": "2024-01-01T00:00:00.000Z", "lastUpdated": "2024-01-01T00:00:00.000Z",
  "accessibility": {"selfService": false, "errorRedirectUrl": null, "loginRedirectUrl": null},
  "visibility": {"autoSubmitToolbar": false, "hide": {"iOS": false, "web": false}, "appLinks": {}},
  "features": [], "credentials": %s, "settings": %s, "_links": {}
}`, name, signOnMode, credentials, settings)
}

const (
	testAppNotifications = `"implicitAssignment": false, "notes": {"admin": null, "enduser": null}`
	testSigningKey       = `{"id": "pks1sigEXAMPLE", "kty": "RSA", "alg": "RS256", "use": "sig", "kid": "sig-kid", "e": "AQAB", "n": "AJncrzOrouIUCSMlRL0HU", "status": "ACTIVE"}`
	testEncryptionKey    = `{"id": "pks1encEXAMPLE", "kty": "RSA", "use": "enc", "kid": "enc-kid", "e": "AQAB", "n": "AJncrzOrouIUCSMlRL0HU", "status": "ACTIVE"}`
	testECSigningKey     = `{"id": "pks1ecEXAMPLE", "kty": "EC", "use": "sig", "kid": "ec-kid", "x": "f83OJ3D2xF1Bg8vub9tLe1gHMzV76e8Tus9uPHvRVEU", "y": "x_FEzRu9m36HLN_tue659LNpXW6pCyStikYjKIWI5a0", "status": "ACTIVE"}`
)

func listOneApplication(t *testing.T, app string) ListApplications200ResponseInner {
	t.Helper()
	client := newStubClient(t, "["+app+"]")
	apps, _, err := client.ApplicationAPI.ListApplications(context.Background()).Execute()
	require.NoError(t, err)
	require.Len(t, apps, 1)
	return apps[0]
}

// Catalogue apps carry template-specific settings, so the generic app
// properties that are optional in the API must not be required by the models.
func TestListApplications_CatalogueApps(t *testing.T) {
	t.Run("SWA catalogue app without the generic SWA fields", func(t *testing.T) {
		app := listOneApplication(t, testApp("dropbox_for_business", "BROWSER_PLUGIN",
			`{"scheme": "EDIT_USERNAME_AND_PASSWORD", "revealPassword": false}`,
			`{"app": {"silentProvisioning": false}, `+testAppNotifications+`}`))
		require.NotNil(t, app.BrowserPluginApplication)
		settings := app.BrowserPluginApplication.GetSettings()
		appSettings := settings.GetApp()
		_, ok := appSettings.GetUrlOk()
		require.False(t, ok)
		require.Equal(t, false, appSettings.AdditionalProperties["silentProvisioning"])
	})

	t.Run("SWA app with the generic SWA fields", func(t *testing.T) {
		app := listOneApplication(t, testApp("template_swa", "BROWSER_PLUGIN",
			`{"scheme": "EDIT_USERNAME_AND_PASSWORD", "revealPassword": false}`,
			`{"app": {"buttonField": "btn", "passwordField": "pw", "url": "https://example.com/login", "usernameField": "user"}, `+testAppNotifications+`}`))
		require.NotNil(t, app.BrowserPluginApplication)
		settings := app.BrowserPluginApplication.GetSettings()
		appSettings := settings.GetApp()
		require.Equal(t, "btn", appSettings.GetButtonField())
		require.Equal(t, "pw", appSettings.GetPasswordField())
		require.Equal(t, "https://example.com/login", appSettings.GetUrl())
		require.Equal(t, "user", appSettings.GetUsernameField())
	})

	t.Run("OIDC catalogue app without grant_types", func(t *testing.T) {
		app := listOneApplication(t, testApp("example_oidc_connector", "OPENID_CONNECT",
			`{"oauthClient": {"client_id": "0oa1abcdEXAMPLE"}}`,
			`{"app": {}, "oauthClient": {"application_type": "web", "client_uri": null, "logo_uri": null, "redirect_uris": ["https://example.com/callback"]}, `+testAppNotifications+`}`))
		require.NotNil(t, app.OpenIdConnectApplication)
		settings := app.OpenIdConnectApplication.GetSettings()
		oauthClient := settings.GetOauthClient()
		_, ok := oauthClient.GetGrantTypesOk()
		require.False(t, ok)
		require.Equal(t, []string{"https://example.com/callback"}, oauthClient.GetRedirectUris())
	})

	t.Run("bookmark catalogue app without url", func(t *testing.T) {
		app := listOneApplication(t, testApp("example_bookmark", "BOOKMARK",
			`{"signing": {}, "userNameTemplate": {"template": "${source.login}", "type": "BUILT_IN"}}`,
			`{"app": {"subDomain": "example"}, `+testAppNotifications+`}`))
		require.NotNil(t, app.BookmarkApplication)
		settings := app.BookmarkApplication.GetSettings()
		appSettings := settings.GetApp()
		_, ok := appSettings.GetUrlOk()
		require.False(t, ok)
	})

	t.Run("bookmark app with url", func(t *testing.T) {
		app := listOneApplication(t, testApp("bookmark", "BOOKMARK",
			`{"signing": {}, "userNameTemplate": {"template": "${source.login}", "type": "BUILT_IN"}}`,
			`{"app": {"url": "https://example.com", "requestIntegration": false}, `+testAppNotifications+`}`))
		require.NotNil(t, app.BookmarkApplication)
		settings := app.BookmarkApplication.GetSettings()
		appSettings := settings.GetApp()
		require.Equal(t, "https://example.com", appSettings.GetUrl())
	})
}

// The JWKS of an OIDC client mixes signing and encryption keys. The "use"
// member tells them apart; without it every RSA key matched both schemas.
func TestListApplications_OIDCClientJwks(t *testing.T) {
	app := listOneApplication(t, testApp("oidc_client", "OPENID_CONNECT",
		`{"oauthClient": {"client_id": "0oa1abcdEXAMPLE", "token_endpoint_auth_method": "private_key_jwt"}}`,
		`{"app": {}, "oauthClient": {"application_type": "service", "grant_types": ["client_credentials"], "response_types": ["token"], "token_endpoint_auth_method": "private_key_jwt", "jwks": {"keys": [`+
			testSigningKey+`, `+testEncryptionKey+`, `+testECSigningKey+`]}}, `+testAppNotifications+`}`))
	require.NotNil(t, app.OpenIdConnectApplication)
	settings := app.OpenIdConnectApplication.GetSettings()
	oauthClient := settings.GetOauthClient()
	jwks := oauthClient.GetJwks()
	keys := jwks.GetKeys()
	require.Len(t, keys, 3)

	requireSigningKey(t, keys[0], "RSA", "sig-kid")
	requireEncryptionKey(t, keys[1], "enc-kid")
	requireSigningKey(t, keys[2], "EC", "ec-kid")
}

func TestListJwk(t *testing.T) {
	t.Run("signing and encryption keys", func(t *testing.T) {
		client := newStubClient(t, "["+testSigningKey+", "+testEncryptionKey+"]")
		keys, _, err := client.ApplicationSSOPublicKeysAPI.ListJwk(context.Background(), "0oa1abcdEXAMPLE").Execute()
		require.NoError(t, err)
		require.Len(t, keys, 2)
		requireSigningKey(t, keys[0], "RSA", "sig-kid")
		requireEncryptionKey(t, keys[1], "enc-kid")
	})

	t.Run("key without use decodes as a signing key", func(t *testing.T) {
		client := newStubClient(t, `[{"id": "pks1nouseEXAMPLE", "kty": "RSA", "kid": "no-use-kid", "e": "AQAB", "n": "AJncrzOrouIUCSMlRL0HU", "status": "ACTIVE"}]`)
		keys, _, err := client.ApplicationSSOPublicKeysAPI.ListJwk(context.Background(), "0oa1abcdEXAMPLE").Execute()
		require.NoError(t, err)
		require.Len(t, keys, 1)
		requireSigningKey(t, keys[0], "RSA", "no-use-kid")
	})
}

func requireSigningKey(t *testing.T, key ListJwk200ResponseInner, kty, kid string) {
	t.Helper()
	require.Nil(t, key.OAuth2ClientJsonEncryptionKeyResponse)
	require.NotNil(t, key.OAuth2ClientJsonSigningKeyResponse)
	switch kty {
	case "RSA":
		rsa := key.OAuth2ClientJsonSigningKeyResponse.OAuth2ClientJsonWebKeyRsaResponse
		require.NotNil(t, rsa)
		require.Equal(t, kid, rsa.GetKid())
		require.Equal(t, "AQAB", rsa.GetE())
	case "EC":
		ec := key.OAuth2ClientJsonSigningKeyResponse.OAuth2ClientJsonWebKeyECResponse
		require.NotNil(t, ec)
		require.Equal(t, kid, ec.GetKid())
	default:
		t.Fatalf("unexpected kty %q", kty)
	}
}

func requireEncryptionKey(t *testing.T, key ListJwk200ResponseInner, kid string) {
	t.Helper()
	require.Nil(t, key.OAuth2ClientJsonSigningKeyResponse)
	require.NotNil(t, key.OAuth2ClientJsonEncryptionKeyResponse)
	require.Equal(t, "enc", key.OAuth2ClientJsonEncryptionKeyResponse.GetUse())
	require.Equal(t, kid, key.OAuth2ClientJsonEncryptionKeyResponse.GetKid())
}
