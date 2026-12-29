export function cipherTokenResponse(accessToken: string, seconds: number, credentialId?: string) {
  return Response.json({
    access_token: accessToken,
    expires_in: seconds,
    issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
    token_type: "DPoP",
    ...(credentialId === undefined ? {} : { credential_id: credentialId }),
  });
}

export function unregisteredPodResponse(session: string) {
  return Response.json(
    {
      error: "invalid_grant",
      error_description: `pod_session_not_registered: No registration says this pod may write under the session name '${session}'. A pod writes under a session name its deployment registered for it.`,
    },
    { status: 400 }
  );
}
