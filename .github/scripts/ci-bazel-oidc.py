#!/usr/bin/env python3
"""Return a GitHub Actions identity token to Bazel for the configured TLS endpoint."""

import json
import os
import sys
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, *_args):
        return None


def token():
    endpoint = urlsplit(os.environ['BAZEL_REMOTE_EXECUTOR'])
    requested = urlsplit(json.load(sys.stdin)['uri'])
    if (endpoint.scheme != 'grpcs' or not endpoint.hostname or
            requested.scheme not in ('grpcs', 'https') or requested.username is not None or
            requested.hostname != endpoint.hostname or (requested.port or 443) != (endpoint.port or 443)):
        raise ValueError('unexpected credential scope')
    issuer = urlsplit(os.environ['ACTIONS_ID_TOKEN_REQUEST_URL'])
    if issuer.scheme != 'https' or not issuer.hostname or issuer.username is not None:
        raise ValueError('unexpected issuer URL')
    query = [(key, value) for key, value in parse_qsl(issuer.query) if key != 'audience']
    query.append(('audience', os.environ['BAZEL_REMOTE_AUDIENCE']))
    url = urlunsplit(issuer._replace(query=urlencode(query)))
    request = Request(url, headers={'Authorization': 'Bearer ' + os.environ['ACTIONS_ID_TOKEN_REQUEST_TOKEN']})
    with build_opener(NoRedirect).open(request, timeout=8) as response:
        value = json.load(response)['value']
    if not isinstance(value, str) or not value or any(char.isspace() for char in value):
        raise ValueError('invalid issuer response')
    return value


if __name__ == '__main__':
    if sys.argv[1:] != ['get']:
        sys.exit('Bazel credential helper requires the get command.')
    try:
        value = token()
    except (KeyError, OSError, TypeError, ValueError):
        sys.exit('Cannot get a GitHub Actions identity token for the Bazel executor.')
    print(json.dumps({'headers': {'Authorization': ['Bearer ' + value]}}))
