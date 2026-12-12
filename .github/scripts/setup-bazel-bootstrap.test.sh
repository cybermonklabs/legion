#!/usr/bin/env bash
# Exercise the sourced installer and the current action's actual install step. HTTP payloads
# are shell fixtures, never real Bazel binaries. No installed fixture is executed.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$@" <<'PY'
import hashlib
import http.server
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import threading
import unittest
import yaml

SCRIPTS=Path(sys.argv[1]); REPO=SCRIPTS.parent.parent
BOOTSTRAP=REPO/'.github/actions/setup-bazel/bootstrap.sh'
ACTION=yaml.safe_load((REPO/'.github/actions/setup-bazel/action.yml').read_text())['runs']['steps'][0]['run']


class Bootstrap(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp=tempfile.TemporaryDirectory(prefix='setup-bazel-test.')
        cls.addClassCleanup(cls.temp.cleanup)
        cls.root=Path(cls.temp.name)
        cls.payloads={name:('#!/bin/sh\necho '+name+' >> "$BOOTSTRAP_EXECUTIONS"\n').encode()
                      for suffix in ('','-aarch64') for name in ('bazelisk'+suffix,'bazel'+suffix,'bazel-diff'+suffix)}
        cls.digests={name:hashlib.sha256(body).hexdigest() for name,body in cls.payloads.items()}
        cls.requests=[]; cls.mode='ok'; cls.row='bazelisk'
        owner=cls
        class Origin(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                owner.requests.append(self.path)
                if self.path.startswith('/ghcr/token?'):
                    body=b'{"token":"fixture-token"}'
                else:
                    primary=self.path.startswith('/github/')
                    row=self.path.rsplit('/',1)[-1] if primary else next((name for name,digest in owner.digests.items() if self.path.endswith(':'+digest)),None)
                    if row not in owner.payloads or owner.mode=='all-fail' or row==owner.row and (owner.mode=='both-fail' or primary and owner.mode in ('primary-fail','mirror-corrupt')):
                        self.send_error(404); return
                    body=owner.payloads[row]
                    if row==owner.row and (primary and owner.mode=='primary-corrupt' or not primary and owner.mode=='mirror-corrupt'):
                        body+=b'changed bytes\n'
                self.send_response(200); self.send_header('Content-Length',str(len(body))); self.end_headers(); self.wfile.write(body)
            def log_message(self,*args): pass
        cls.server=http.server.HTTPServer(('127.0.0.1',0),Origin)
        cls.thread=threading.Thread(target=cls.server.serve_forever,daemon=True); cls.thread.start()
        cls.addClassCleanup(cls.server.server_close); cls.addClassCleanup(cls.server.shutdown)
        cls.base='http://127.0.0.1:'+str(cls.server.server_address[1])
        cls.checkout=cls.root/'checkout'; (cls.checkout/'.github/scripts').mkdir(parents=True)
        shutil.copy2(SCRIPTS/'ci-tools.sh',cls.checkout/'.github/scripts/ci-tools.sh')
        (cls.checkout/'.bazelversion').write_text('9.9.9\n')
        rows=[]
        for suffix in ('','-aarch64'):
            for name,version in (('bazelisk','1.0.0'),('bazel','9.9.9'),('bazel-diff','2.0.0')):
                row=name+suffix
                rows.append(dict(name=row,version=version,digest=cls.digests[row],digest_of='the fixture executable',
                    primary_source='github-release',primary=f'https://github.com/example/{row}/releases/download/v{version}/{row}',
                    primary_digest='',primary_digest_of='',primary_member='',second_source='ghcr-mirror',max_time=2))
        cls.manifest=yaml.safe_dump(dict(registry='ghcr.io/example/fixture/ci',tools=rows))
        (cls.checkout/'.github/ci-tools.yaml').write_text(cls.manifest)
        cls.bin=cls.root/'bin'; cls.bin.mkdir()
        scripts={
            'curl':'#!/bin/sh\nexec '+shutil.which('curl')+' "$@" --retry 0\n',
            'uname':'#!/bin/sh\ncase "$1" in -s) echo "${FIXTURE_KERNEL:-Linux}";; -m) echo "$FIXTURE_MACHINE";; *) exit 1;; esac\n',
            'go':'#!/bin/sh\nprintf "%s\\n" "$*" >> "$GO_READS"\ncase "$*" in "env GOCACHE") echo /fixture/go-build;; "env GOMODCACHE") echo /fixture/go-mod;; "env GOROOT") echo /fixture/go-root;; *) exit 1;; esac\n'}
        for name,text in scripts.items():
            path=cls.bin/name; path.write_text(text); path.chmod(0o755)

    def setUp(self):
        type(self).mode='ok'; type(self).row='bazelisk'; self.requests.clear()
        self.dest=self.root/self.id().split('.')[-1]; self.dest.mkdir()
        self.home=self.dest/'home'; self.home.mkdir(); (self.home/'.bazelrc').write_text('caller rc\n')
        self.env=dict(PATH=str(self.bin)+os.pathsep+os.environ['PATH'],HOME=str(self.home),TMPDIR=str(self.dest),
            FIXTURE_MACHINE='x86_64',BOOTSTRAP_EXECUTIONS=str(self.dest/'executed'),GO_READS=str(self.dest/'go-reads'),
            CI_TOOLS_GITHUB_BASE=self.base+'/github',CI_TOOLS_GHCR_BASE=self.base+'/ghcr')

    def install(self,machine='x86_64',diff='true',reuse='true',strict=True,**extra):
        shell=['bash']+(['-euo','pipefail'] if strict else [])
        body='source "$1"; setup_bazel_install "$2" "$3" "$4" "$5" "$6"; status=$?; [ "$status" -eq 0 ] || exit "$status"; printf "PATH=%s\\nBAZELISK_HOME=%s\\nBAZELISK_VERIFY_SHA256=%s\\n" "$PATH" "$BAZELISK_HOME" "$BAZELISK_VERIFY_SHA256"'
        self.result=subprocess.run([*shell,'-c',body,'_',str(BOOTSTRAP),str(self.checkout),str(self.dest/'private bin'),str(self.dest/'bazelisk'),diff,reuse],
            cwd=self.dest,env={**self.env,'FIXTURE_MACHINE':machine,**extra},capture_output=True,text=True,timeout=20)
        return self.result.returncode

    def files_match(self,suffix='',diff=True):
        digest=self.digests['bazel'+suffix]
        for path,name in ((self.dest/'private bin/bazel','bazelisk'+suffix),(self.dest/f'bazelisk/downloads/sha256/{digest}/bin/bazel','bazel'+suffix)):
            self.assertEqual(path.read_bytes(),self.payloads[name]); self.assertTrue(os.access(path,os.X_OK))
        if diff: self.assertEqual((self.dest/'private bin/bazel-diff').read_bytes(),self.payloads['bazel-diff'+suffix])
        metadata=self.dest/f'bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-{"arm64" if suffix else "x86_64"}'
        self.assertEqual(metadata.read_text(),digest); self.assertEqual(metadata.stat().st_mode&0o777,0o644)
        self.assertFalse((self.dest/'executed').exists(),'downloaded fixture was executed')
        self.assertEqual((self.home/'.bazelrc').read_text(),'caller rc\n')

    def test_source_has_no_side_effects(self):
        done=subprocess.run(['bash','-c','options=$-; path=$PATH; source "$1"; [ "$options" = "$-" ] && [ "$path" = "$PATH" ] && [ -z "${BAZELISK_HOME+x}${BAZELISK_VERIFY_SHA256+x}" ] && declare -F setup_bazel_install >/dev/null && ! declare -F ci_tools_fetch >/dev/null','_',str(BOOTSTRAP)],env=self.env,capture_output=True,text=True)
        self.assertEqual(done.returncode,0,done.stderr); self.assertFalse(self.requests)

    def test_fresh_warm_and_action_reuse_modes(self):
        self.assertEqual(self.install(),0,self.result.stderr); self.files_match()
        type(self).mode='all-fail'; self.requests.clear()
        (self.dest/'private bin/bazel').chmod(0o644)
        self.assertEqual(self.install(strict=False),0,self.result.stderr); self.files_match(); self.assertFalse(self.requests)
        type(self).mode='ok'; self.requests.clear()
        (self.dest/'private bin/bazel-diff').write_text('changed')
        self.assertEqual(self.install(reuse='false'),0,self.result.stderr); self.files_match()
        self.assertEqual(len([path for path in self.requests if path.startswith('/github/')]),3)

    def test_split_installers_require_the_published_row_and_arguments(self):
        body='''source "$1" || exit 1
early=0
setup_bazel_install_diff "$3" false || early=$?
[ "$early" -eq 2 ] || exit 1
setup_bazel_install_bazel "$2" "$3" "$4" false || exit 1
bare=0
setup_bazel_install_diff || bare=$?
[ "$bare" -eq 2 ] && [ "$setup_bazel_diff_row" = bazel-diff ] || exit 1
setup_bazel_install_diff "$3" false || exit 1
'''
        done=subprocess.run(['bash','-c',body,'_',str(BOOTSTRAP),str(self.checkout),
            str(self.dest/'private bin'),str(self.dest/'bazelisk')],cwd=self.dest,env=self.env,
            capture_output=True,text=True,timeout=20)
        self.assertEqual(done.returncode,0,done.stderr)
        self.files_match()

    def test_row_mapping_omission_and_platform_refusals(self):
        for machine,suffix in (('aarch64','-aarch64'),('arm64','-aarch64'),('x86_64','')):
            self.assertEqual(self.install(machine=machine,reuse='false'),0,self.result.stderr); self.files_match(suffix)
        (self.dest/'private bin/bazel-diff').unlink(); self.requests.clear()
        self.assertEqual(self.install(diff='false'),0,self.result.stderr)
        self.assertFalse((self.dest/'private bin/bazel-diff').exists()); self.assertFalse(self.requests)
        for machine,kernel in (('ppc64le','Linux'),('arm64','Darwin')):
            self.requests.clear()
            self.assertEqual(self.install(machine=machine,FIXTURE_KERNEL=kernel),1)
            self.assertFalse(self.requests); self.assertIn(machine if kernel=='Linux' else kernel,self.result.stderr)

    def test_pin_and_manifest_binding(self):
        (self.checkout/'.bazelversion').write_text('0.0.0\n')
        try:
            for strict in (False,True):
                self.assertEqual(self.install(strict=strict),1); self.assertFalse(self.requests)
                self.assertIn('.bazelversion pins 0.0.0',self.result.stderr)
        finally: (self.checkout/'.bazelversion').write_text('9.9.9\n')
        manifest=self.dest/'override.yaml'; manifest.write_text(self.manifest)
        (self.checkout/'.github/ci-tools.yaml').write_text('tools: []\n')
        try:
            self.assertEqual(self.install(CI_TOOLS_MANIFEST=str(manifest)),0,self.result.stderr); self.files_match()
        finally: (self.checkout/'.github/ci-tools.yaml').write_text(self.manifest)

    def test_corrupt_cached_bytes_are_refused_without_repair(self):
        self.assertEqual(self.install(),0,self.result.stderr)
        paths=[self.dest/'private bin/bazel',self.dest/f'bazelisk/downloads/sha256/{self.digests["bazel"]}/bin/bazel',self.dest/'private bin/bazel-diff']
        for path in paths:
            original=path.read_bytes(); path.write_text('changed bytes\n'); self.requests.clear()
            self.assertEqual(self.install(strict=False),1); self.assertFalse(self.requests)
            self.assertEqual(path.read_text(),'changed bytes\n'); self.assertIn('the setup-bazel cache',self.result.stderr)
            path.write_bytes(original)

    def test_transport_fallback_and_digest_refusals(self):
        for mode,status in (('primary-fail',0),('both-fail',1),('primary-corrupt',1),('mirror-corrupt',1)):
            for row in ('bazelisk','bazel','bazel-diff'):
                for path in (self.dest/'private bin',self.dest/'bazelisk'):
                    if path.exists(): shutil.rmtree(path)
                type(self).mode=mode; type(self).row=row; self.requests.clear()
                self.assertEqual(self.install(strict=False),status,self.result.stderr)
                if status==0: self.files_match()
                else:
                    failed=self.dest/('bazelisk/downloads/sha256/'+self.digests['bazel']+'/bin/bazel' if row=='bazel' else
                                      'private bin/bazel' if row=='bazelisk' else 'private bin/bazel-diff')
                    self.assertFalse(failed.exists(),'unverified or unavailable bytes reached the installed path')
                    if row!='bazel-diff':
                        self.assertFalse((self.dest/'bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-x86_64').exists())
                if mode=='primary-corrupt': self.assertFalse(any(path.startswith('/ghcr/') for path in self.requests))
                self.assertFalse((self.dest/'executed').exists())

    def test_metadata_publication_keeps_the_open_inode_and_cleans_only_its_stage(self):
        self.assertEqual(self.install(),0,self.result.stderr)
        metadata=self.dest/f'bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-x86_64'
        unrelated=metadata.with_suffix('.unrelated'); unrelated.write_text('unrelated')
        script=self.dest/'mv'; real=shutil.which('mv')
        script.write_text('#!/usr/bin/env python3\nimport json,os,subprocess,sys\nfrom pathlib import Path\nargs=sys.argv[1:]\nstage,target=map(Path,args[-2:])\nwith target.open() as held:\n before=held.read()\n status=73 if os.environ["REFUSE"]=="true" else subprocess.run(['+repr(real)+',*args]).returncode\n held.seek(0)\n Path(os.environ["OBSERVATION"]).write_text(json.dumps(dict(before=before,held_after=held.read(),visible=target.read_text(),stage=str(stage),staged=stage.read_text() if stage.exists() else target.read_text())))\nsys.exit(status)\n')
        script.chmod(0o755)
        for refuse in ('false','true'):
            metadata.write_text('previous digest')
            self.assertEqual(self.install(strict=False,PATH=str(self.dest)+os.pathsep+self.env['PATH'],REFUSE=refuse,OBSERVATION=str(self.dest/'observation')),1 if refuse=='true' else 0)
            observed=json.loads((self.dest/'observation').read_text())
            self.assertEqual(observed['before'],'previous digest'); self.assertEqual(observed['held_after'],'previous digest')
            self.assertEqual(observed['visible'],'previous digest' if refuse=='true' else self.digests['bazel'])
            self.assertFalse(Path(observed['stage']).exists()); self.assertEqual(unrelated.read_text(),'unrelated')

    def action(self,diff='true',go='true',job='fixture-job',restore='true',disk='true'):
        runner=self.dest/'runner'; runner.mkdir(exist_ok=True)
        self.result=subprocess.run(['bash','-c',ACTION],cwd=self.checkout,env={**self.env,
            'GITHUB_ACTION_PATH':str(REPO/'.github/actions/setup-bazel'),'GITHUB_WORKSPACE':str(self.checkout),
            'RUNNER_TEMP':str(runner),'GITHUB_ENV':str(self.dest/'github-env'),'GITHUB_PATH':str(self.dest/'github-path'),
            'WITH_BAZEL_DIFF':diff,'EXPORT_GO_ENV':go,'JOB':job,'RESTORE_CACHE':restore,'RESTORE_DISK_CACHE':disk},capture_output=True,text=True,timeout=20)
        return self.result.returncode

    def test_actual_action_exports_and_second_call_refetches(self):
        self.assertEqual(self.action(),0,self.result.stderr)
        expected=f'BAZELISK_HOME={self.dest}/runner/bazelisk\nBAZELISK_VERIFY_SHA256={self.digests["bazel"]}\nGOCACHE=/fixture/go-build\nGOMODCACHE=/fixture/go-mod\nGOROOT=/fixture/go-root\n'
        self.assertEqual((self.dest/'github-env').read_text(),expected)
        self.assertEqual((self.dest/'github-path').read_text(),str(self.dest/'runner/bazel-bin')+'\n')
        self.assertEqual((self.home/'.bazelrc').read_text(),'common --repository_cache=/tmp/legion-bazel/repository-cache\ncommon --disk_cache=/tmp/legion-bazel/disk-cache\n')
        self.requests.clear(); type(self).mode='primary-fail'; type(self).row='bazel'
        self.assertEqual(self.action(),0,self.result.stderr)
        self.assertEqual({path.rsplit('/',1)[-1] for path in self.requests if path.startswith('/github/')},
                         {'bazelisk','bazel','bazel-diff'})
        primary='/github/example/bazel/releases/download/v9.9.9/bazel'
        mirror='/ghcr/v2/example/fixture/ci/blobs/sha256:'+self.digests['bazel']
        self.assertIn(primary,self.requests)
        self.assertTrue(any(path.startswith('/ghcr/token?') for path in self.requests))
        self.assertIn(mirror,self.requests)
        self.assertLess(self.requests.index(primary),self.requests.index(mirror))
        runner=self.dest/'runner'
        for path,row in ((runner/'bazel-bin/bazel','bazelisk'),
                         (runner/f'bazelisk/downloads/sha256/{self.digests["bazel"]}/bin/bazel','bazel'),
                         (runner/'bazel-bin/bazel-diff','bazel-diff')):
            self.assertEqual(path.read_bytes(),self.payloads[row])
            self.assertTrue(os.access(path,os.X_OK))
        metadata=runner/'bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-x86_64'
        self.assertEqual(metadata.read_text(),self.digests['bazel'])
        self.assertFalse((self.dest/'executed').exists())

    def test_actual_action_missing_job_and_failed_optional_fetch(self):
        self.assertEqual(self.action(job=''),1); self.assertFalse(self.requests)
        self.assertFalse((self.dest/'github-env').exists())
        type(self).mode='both-fail'; type(self).row='bazel-diff'
        self.assertEqual(self.action(),1)
        self.assertIn('GOROOT=/fixture/go-root',(self.dest/'github-env').read_text())
        self.assertFalse((self.dest/'github-path').exists())
        self.assertEqual((self.home/'.bazelrc').read_text(),'caller rc\n')

    def test_actual_action_omitted_options_and_repository_cache_only(self):
        self.assertEqual(self.action(diff='false',go='false',job='',restore='false'),0,self.result.stderr)
        self.assertFalse((self.dest/'go-reads').exists()); self.assertFalse((self.dest/'runner/bazel-bin/bazel-diff').exists())
        self.assertEqual(self.action(diff='false',go='false',job='',disk='false'),0,self.result.stderr)


unittest.main(argv=[sys.argv[0],*sys.argv[2:]],verbosity=2)
PY
