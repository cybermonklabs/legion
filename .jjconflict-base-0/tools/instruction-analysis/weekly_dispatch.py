"""Read source events and publish one weekly report with the Job's broker exchange."""

import json
import os
from base64 import urlsafe_b64encode
from hashlib import sha256
from pathlib import Path
from time import monotonic, time
from urllib.error import HTTPError, URLError
from urllib.parse import quote, urlencode, urlsplit
from urllib.request import ProxyHandler, Request, build_opener
from uuid import uuid4

from sources import NoRedirect, SourceError


class Dispatch:
    def __init__(self):
        import jwt
        from cryptography.hazmat.primitives.asymmetric import ec

        self.jwt = jwt
        self.key = ec.generate_private_key(ec.SECP256R1())
        self.jwk = json.loads(jwt.algorithms.ECAlgorithm.to_jwk(self.key.public_key()))
        self.public = self._origin('ANALYSIS_DISPATCH_PUBLIC_URL', {'https'})
        self.internal = self._origin('DISPATCH_URL', {'http', 'https'})
        self.broker = self._origin('AGENT_SECRETS_URL', {'https'})
        self.subject_file = Path(os.environ.get('ANALYSIS_DISPATCH_EXCHANGE_TOKEN_FILE',
                                                '/var/run/dispatch-exchange/token'))
        self.token = None
        self.until = 0
        self.opener = build_opener(ProxyHandler({}), NoRedirect())

    @staticmethod
    def _origin(name, schemes):
        origin = os.environ[name].rstrip('/')
        url = urlsplit(origin)
        if (url.scheme not in schemes or not url.hostname or url.username is not None
                or url.path or url.query or url.fragment):
            raise SourceError(f'{name} must be a credential-free origin')
        return origin

    def _proof(self, method, url, token=None):
        claims = {'jti': str(uuid4()), 'htm': method, 'htu': url.split('?', 1)[0], 'iat': int(time())}
        if token is not None:
            claims['ath'] = urlsafe_b64encode(sha256(token.encode()).digest()).rstrip(b'=').decode()
        return self.jwt.encode(claims, self.key, algorithm='ES256', headers={'typ': 'dpop+jwt', 'jwk': self.jwk})

    def _send(self, method, url, data=None, headers=None):
        try:
            with self.opener.open(Request(url, data=data, headers=headers or {}, method=method), timeout=90) as reply:
                return reply.status, json.load(reply)
        except HTTPError as err:
            err.close()
            return err.code, None
        except (OSError, URLError, ValueError):
            raise SourceError('weekly Dispatch request failed') from None

    def _trade(self):
        target = self.broker + '/v1/oauth/token'
        data = urlencode({'grant_type': 'urn:ietf:params:oauth:grant-type:token-exchange',
                          'client_id': 'dispatch-token-exchange',
                          'subject_token': self.subject_file.read_text().strip(),
                          'subject_token_type': 'urn:envoy:params:oauth:token-type:kubernetes-service-account'}).encode()
        status, reply = self._send('POST', target, data,
                                   {'Content-Type': 'application/x-www-form-urlencoded',
                                    'DPoP': self._proof('POST', target)})
        if status != 200 or not reply.get('access_token') or type(reply.get('expires_in')) is not int:
            raise SourceError(f'weekly pod Dispatch exchange refused (HTTP {status})')
        self.token = reply['access_token']
        self.until = monotonic() + max(1, reply['expires_in'] - 60)

    def call(self, method, path, body=None):
        if not path.startswith('/api/') or '\\' in path or '#' in path:
            raise ValueError('invalid weekly Dispatch request path')
        if self.token is None or monotonic() >= self.until:
            self._trade()
        headers = {'Accept': 'application/json', 'Content-Type': 'application/json',
                   'Authorization': 'DPoP ' + self.token,
                   'DPoP': self._proof(method, self.public + path, self.token)}
        status, reply = self._send(method, self.internal + path, None if body is None else json.dumps(body).encode(),
                                   headers)
        if status not in (200, 201):
            raise SourceError(f'weekly Dispatch {method} refused (HTTP {status})')
        return reply

    def get(self, path):
        return self.call('GET', path)

    def publish(self, issue, name, content):
        # Dispatch's v1 list is unpaginated, so an old matching name cannot
        # hide outside the first page after an ambiguous POST.
        base = '/api/v1/issues/' + quote(issue, safe='') + '/artifacts'
        existing = [item for item in self.get(base) if item['name'] == name]
        if len(existing) > 1:
            raise SourceError('weekly Dispatch report name is ambiguous')
        if existing:
            artifact = existing[0]
        else:
            reply = self.call('POST', base.replace('/v1/', '/v2/', 1),
                              {'name': name, 'content': content, 'summary': 'Weekly instruction analysis'})
            artifact = reply.get('artifact', reply)
        found = self.get('/api/v1/artifacts/' + quote(artifact['id'], safe='') + '/versions/1')
        if found.get('markdown', '').rstrip() != content.rstrip():
            raise SourceError('published Dispatch report did not match its sealed content')
        return artifact['id']
