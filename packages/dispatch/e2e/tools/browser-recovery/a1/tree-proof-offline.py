from pathlib import Path
import hashlib,os,subprocess,sys,tarfile,tempfile,json
root,home,scratch=map(Path,sys.argv[1:]);assert all(p.is_absolute()for p in (root,home,scratch));tmp=Path(tempfile.mkdtemp(dir=scratch,prefix='projection-'));base='30c2a8b6c0f9d0bde3b824f70e1673efc7e5cebf';a1='66e85a8b38832101e1834e984e6e0561854d6054';tree='6b894cdade44544f287909dd13ccfaa44eaaa22e'
def git(*args,stdin=None):
 result=subprocess.run(['git','--no-lazy-fetch','-C',str(root),*args],env={**os.environ,'GIT_INDEX_FILE':str(tmp/'private-index'),'GIT_NO_LAZY_FETCH':'1','GIT_ALLOW_PROTOCOL':''},input=stdin,timeout=10,capture_output=True)
 if result.returncode:raise RuntimeError((args,result.returncode,result.stderr[-350:]))
 return result.stdout
def check(label,expected):
 actual=git('write-tree','--missing-ok').decode().strip();assert actual==expected,(label,actual,expected);print(label,actual)
def update(name,content):
 hashed=git('hash-object','-w','--stdin',stdin=content).decode().strip();git('update-index','--add','--cacheinfo','100644,'+hashed+','+name)
with tarfile.open(home/'input.tar.gz')as t,tarfile.open(home/'remaining.tar.gz')as u:
 read=lambda bundle,name:bundle.extractfile(name).read();patch=read(t,'a1.patch');assert patch==read(u,'a1.patch')==(home/'a1.patch').read_bytes()
 git('read-tree',base)
 try:check('control',tree)
 except AssertionError as e:print('CONTROL omitted A1 patch',e)
 else:raise AssertionError('wrong tree accepted')
 git('apply','--cached','-',stdin=patch);check('delivery',tree);assert git('rev-parse',a1+'^{tree}').decode().strip()==tree
 for b,path,label,expected in [(t,'index-only.patch','initial private selector','73aa6eadf21dd6cffbf6b516cf241de99f2c9967'),(u,'index-v2.patch','corrected private selector','5f6e364093fc7aaa4bc3d238fe2da84ca21ba513')]:
  git('read-tree',a1);git('apply','--cached','-',stdin=read(b,path));check(label,expected)
 git('read-tree',a1);launcher='packages/dispatch/e2e/run-browser-shard.sh';git('update-index','--cacheinfo','100755,'+git('rev-parse',base+':'+launcher).decode().strip()+','+launcher);check('fresh init','5dd4d177ba1652f5706e1ad4b562d31b0e86235a')
 git('read-tree',a1);fp='packages/dispatch/e2e/first-page-evidence.ts';src='packages/dispatch/e2e/test.ts';original=git('show',a1+':'+src);needle=b'import { test as base } from "@playwright/test";';assert original.count(needle)==1;update(src,original.replace(needle,b'import { evidenceTest as base } from "./first-page-evidence";'));update(fp,read(u,'first-page-evidence.ts'));check('instrumented Inbox','bba13237334ef1b163e1e097ffbc09d48ea52489')
