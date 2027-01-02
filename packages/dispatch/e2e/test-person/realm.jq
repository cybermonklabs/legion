def id_token_claim:
  {"id.token.claim": "true", "access.token.claim": "false", "userinfo.token.claim": "false", "introspection.token.claim": "false"};

def pool_mappers:
  [
    {
      name: "pool username",
      protocol: "openid-connect",
      protocolMapper: "oidc-usermodel-property-mapper",
      config: (id_token_claim + {"user.attribute": "username", "claim.name": "cognito:username", "jsonType.label": "String"})
    },
    {
      name: "pool groups",
      protocol: "openid-connect",
      protocolMapper: "oidc-group-membership-mapper",
      config: (id_token_claim + {"claim.name": "cognito:groups", "full.path": "false", "multivalued": "true"})
    },
    {
      name: "pool identities",
      protocol: "openid-connect",
      protocolMapper: "oidc-hardcoded-claim-mapper",
      config: (id_token_claim + {"claim.name": "identities", "claim.value": ([{providerName: $provider}] | tojson), "jsonType.label": "JSON"})
    }
  ];

def client($id; $secret):
  {
    clientId: $id,
    enabled: true,
    protocol: "openid-connect",
    publicClient: false,
    clientAuthenticatorType: "client-secret",
    secret: $secret,
    standardFlowEnabled: true,
    implicitFlowEnabled: false,
    directAccessGrantsEnabled: false,
    serviceAccountsEnabled: false,
    consentRequired: false,
    frontchannelLogout: false,
    redirectUris: ($callbacks | split(",")),
    webOrigins: [],
    protocolMappers: pool_mappers
  };

def realm($name; $clients):
  {
    realm: $name,
    enabled: true,
    sslRequired: "none",
    registrationAllowed: false,
    resetPasswordAllowed: false,
    rememberMe: false,
    loginWithEmailAllowed: true,
    duplicateEmailsAllowed: false,
    editUsernameAllowed: false,
    bruteForceProtected: false,
    ssoSessionIdleTimeout: 86400,
    ssoSessionMaxLifespan: 86400,
    offlineSessionIdleTimeout: 86400,
    accessTokenLifespan: 300,
    groups: [{name: $group}],
    clients: $clients,
    components: {
      "org.keycloak.keys.KeyProvider": [
        {
          name: "shared-signing-key",
          providerId: "rsa",
          subComponents: {},
          config: {priority: ["1000"], enabled: ["true"], active: ["true"], algorithm: ["RS256"], privateKey: [$signing_key]}
        }
      ]
    }
  };

if $which == "main" then
  realm($realm; [client($client_id; $client_secret), client($other_client_id; $other_client_secret)])
else
  realm($other_realm; [client($client_id; $client_secret)])
end
