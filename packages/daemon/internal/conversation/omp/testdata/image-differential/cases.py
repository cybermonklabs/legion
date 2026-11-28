"""Generate the pinned image differential inputs (see TestPinnedOMPImageDifferential)."""
import base64
import io
import json
import struct
import sys
import zlib
from pathlib import Path

from PIL import Image
from pillow_heif import register_heif_opener

register_heif_opener()
FORMATS = dict(png='PNG', jpeg='JPEG', gif='GIF', webp='WEBP', bmp='BMP', tiff='TIFF', heic='HEIF', avif='AVIF')
PNG = b'\x89PNG\r\n\x1a\n'
U32BE = struct.Struct('>I')
U32LE = struct.Struct('<I')


def encode(kind, i):
    size = (16 + i % 13, 16 + i % 11)
    image = Image.new('RGB', size)
    image.putdata([((p*13+i)%256, (p*7+3*i)%256, (p*3+5*i)%256) for p in range(size[0]*size[1])])
    buf = io.BytesIO()
    image.save(buf, format=FORMATS[kind])
    body = buf.getvalue()
    decoded = Image.open(io.BytesIO(body))
    decoded.load()  # The OS-codec formats must also be real, intact rasters.
    assert decoded.size == size
    return body


def chunk(kind, data):
    return U32BE.pack(len(data)) + kind + data + U32BE.pack(zlib.crc32(kind + data))


def png(width, height, depth, color, compressed):
    ihdr = struct.pack('>IIBBBBB', width, height, depth, color, 0, 0, 0)
    return PNG + chunk(b'IHDR', ihdr) + chunk(b'IDAT', compressed) + chunk(b'IEND', b'')


def gif_descriptor(body):
    first = 13 + (3 << ((body[10] & 7) + 1) if body[10] & 128 else 0)
    assert body[first] == 0x2c
    return first


def webp(width, height, extended=False):
    vp8l = b'\x2f' + U32LE.pack((width-1) | ((height-1)<<14))
    chunks = b'VP8L' + U32LE.pack(len(vp8l)) + vp8l + b'\0'
    if extended:
        chunks = b'VP8X' + U32LE.pack(10) + bytes(4) + (width-1).to_bytes(3, 'little') + (height-1).to_bytes(3, 'little') + chunks
    return b'RIFF'+U32LE.pack(4+len(chunks))+b'WEBP'+chunks


def resized_header(kind, body, width, height):
    if kind == 'png':
        return png(width, height, 1, 0, zlib.compress(b'\0'))
    if kind == 'jpeg':
        sof = body.index(b'\xff\xc0')
        sos = body.index(b'\xff\xda')
        scan_start = sos + 2 + int.from_bytes(body[sos+2:sos+4], 'big')
        return body[:sof+5]+struct.pack('>HH', height, width)+body[sof+9:scan_start]+b'\xff\xd9'
    if kind == 'gif':
        first = gif_descriptor(body)
        size = struct.pack('<HH', width, height)
        # Bun reads the LZW code-size byte even when only probing dimensions.
        return body[:6]+size+body[10:first+5]+size+body[first+9:first+11]
    if kind == 'webp':
        return webp(width, height)
    if kind == 'bmp':
        return body[:18]+struct.pack('<ii', width, height)+body[26:54]
    if kind == 'tiff':
        modified = bytearray(body)
        end = 10 + 12*int.from_bytes(modified[8:10], 'little')
        for at in range(10, end, 12):
            tag = int.from_bytes(modified[at:at+2], 'little')
            if tag in (256,257):
                modified[at+8:at+12] = U32LE.pack(width if tag == 256 else height)
        return bytes(modified[:end+4])
    # HEIC and AVIF store declared dimensions in an ispe box within meta.
    at = body.index(b'ispe') + 8
    return body[:at]+struct.pack('>II', width, height)+body[at+8:body.index(b'mdat')-4]


rows = []

def inline(name, kind, body=None, *, data=None, damaged=False, declared=None):
    rows.append(dict(name=name, format=kind, mime='image/'+(declared or kind), data=base64.b64encode(body).decode() if body is not None else data, damaged=damaged))


valid = {kind: encode(kind, 0) for kind in FORMATS}
for kind, body in valid.items():
    inline(f'{kind}-valid', kind, body)
    for declared in FORMATS:
        if declared != kind:
            inline(f'{kind}-as-{declared}', kind, body, declared=declared)

jpeg = valid['jpeg']
gif = valid['gif']
bmp = valid['bmp']
for n, tag in [(16383,'at'), (16384,'over')]:
    if tag == 'at':
        # A 1-bit raster at the limit. Feed zeroes through zlib in fixed-size blocks.
        size = n * ((n+7)//8 + 1)
        co = zlib.compressobj()
        compressed = b''.join(co.compress(bytes(m)) for m in [65536]*(size//65536)+[size%65536])+co.flush()
        inline('png-pixels-at', 'png', png(n,n,1,0,compressed))
    else:
        inline('png-pixels-over', 'png', resized_header('png',valid['png'],n,n))
    inline(f'jpeg-pixels-{tag}', 'jpeg', resized_header('jpeg',jpeg,n,n), damaged=tag=='at')
    inline(f'gif-pixels-{tag}', 'gif', resized_header('gif',gif,n,n), damaged=tag=='at')
    # Go's PNG decoder rejects this IDAT before it allocates the declared image.
    inline(f'png-pixels-bad-zlib-{tag}', 'png', png(n,n,8,6,b'\0\0'), damaged=True)
    inline(f'gif-canvas-{tag}', 'gif', gif[:6]+struct.pack('<HH',n,n)+gif[10:])
    inline(f'gif-no-code-size-{tag}', 'gif', resized_header('gif',gif,n,n)[:-1], damaged=tag=='at')
    inline(f'webp-lossless-pixels-{tag}', 'webp', webp(n,n), damaged=tag=='at')
    inline(f'webp-extended-pixels-{tag}', 'webp', webp(n,n,True), damaged=tag=='at')
    mismatch = webp(n,n,True)[:30]+valid['webp'][12:]
    mismatch = mismatch[:4]+U32LE.pack(len(mismatch)-8)+mismatch[8:]
    inline(f'webp-extended-mismatched-{tag}', 'webp', mismatch)
    for sign in [1,-1]:
        inline(f'bmp-pixels-{tag}'+('-top-down' if sign<0 else ''), 'bmp', resized_header('bmp',bmp,n,n*sign))

for kind in ['png','bmp','jpeg']:
    inline(f'bm-junk-as-{kind}', 'junk', b'BMW is a car brand', declared=kind)
    inline(f'other-junk-as-{kind}', 'junk', b'plum', declared=kind)
inline('webp-bad-riff','webp',b'RIFF\x04\0\0\0WEBP')
inline('bmp-bad-dib-size','bmp',bmp[:14]+U32LE.pack(17)+bmp[18:])
inline('bmp-small-data-offset','bmp',bmp[:10]+U32LE.pack(12)+bmp[14:])
inline('bmp-truncated-pixels','bmp',bmp[:55])

exif = b'Exif\0\0'+jpeg
with_thumbnail = jpeg[:2]+b'\xff\xe1'+struct.pack('>H',len(exif)+2)+exif+jpeg[2:]
inline('jpeg-embedded-eoi-valid','jpeg',with_thumbnail)
inline('jpeg-truncated-no-thumbnail','jpeg',jpeg[:-2], damaged=True)
inline('jpeg-truncated-with-thumbnail','jpeg',with_thumbnail[:-2], damaged=True)
inline('jpeg-damaged-scan-with-eoi','jpeg',jpeg[:jpeg.index(b'\xff\xda')+14]+jpeg[-2:], damaged=True)
raw_png = valid['png']
idat = raw_png.index(b'IDAT')
end = idat+4+U32BE.unpack(raw_png[idat-4:idat])[0]
prefix, data, trailer = raw_png[:idat-4], raw_png[idat+4:end], raw_png[end+4:]
inline('png-middle-cut','png',prefix+chunk(b'IDAT',data[:5]+data[len(data)//2:])+trailer, damaged=True)
inline('png-bad-crc','png',raw_png[:end]+bytes([raw_png[end]^1])+raw_png[end+1:], damaged=True)
inline('png-bad-adler','png',prefix+chunk(b'IDAT',data[:-1]+bytes([data[-1]^1]))+trailer, damaged=True)
inline('png-missing-iend','png',raw_png[:-12], damaged=True)
inline('gif-broken-lzw','gif',gif[:-8]+gif[-1:], damaged=True)

# The same decodable bytes in padded and unpadded forms, with a nonzero pad count.
raw_png += b'\0' if len(raw_png)%3 == 0 else b''
padded = base64.b64encode(raw_png).decode()
raw = padded.rstrip('=')
alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/'
for name,payload in dict(padded=padded, unpadded=raw, cr=padded[:8]+'\r'+padded[8:], lf=padded[:8]+'\n'+padded[8:], crlf=padded[:8]+'\r\n'+padded[8:], trailing_lf=padded+'\n', trailing_bits=raw[:-1]+alphabet[alphabet.index(raw[-1])+1]+padded[len(raw):], short_padding=raw+'=' if padded.endswith('==') else raw+'==', excess_padding=padded+'=', empty='', single='A', padding_only='==', url_alphabet='-w').items():
    inline('base64-'+name,'base64',data=payload,declared='png')
for name,value in dict(bad_percent_digits='DaTa:image/png,%GG', bad_percent_first='data:image/png,%x1', short_percent='data:image/png,%7', percent_in_base64='data:image/png;base64,%89', empty='data:image/png;base64,', no_comma='data:image/png%GG', external='https://example.invalid/image.png', percent_png='data:image/png,'+''.join(f'%{b:02X}' for b in valid['png']), percent_junk_plus='data:image/png,%70+lum', no_mime='data:;base64,'+padded, uppercase='DATA:ImAgE/PnG;BASE64,'+raw, mime_parameter='data:image/png;charset=utf-8;base64,'+padded).items():
    rows.append(dict(name='uri-'+name, format='uri', uri=value))

# Keep generated rasters small. The 125 oversized cases per format change only
# headers, so the fixtures themselves never contain a large raster.
for kind in FORMATS:
    for i in range(125):
        body = encode(kind, i+1)
        inline(f'{kind}-intact-{i:03}',kind,body)
        if kind == 'webp':
            # Keep the RIFF tag but damage the codec tag. A byte-only corruption
            # with a valid codec header is also covered by the at-limit cases.
            broken = body[:12]+b'FAIL'+body[16:]
        else:
            broken = body[:len(body)//2]+body[-2:]
        inline(f'{kind}-damaged-{i:03}',kind,broken,damaged=True)
        header_len = dict(png=8,jpeg=3,gif=6,webp=12,bmp=14,tiff=8,heic=24,avif=24)[kind]
        inline(f'{kind}-bare-{i:03}',kind,body[:header_len],damaged=True)
        width = 16384 + (i if kind!='webp' else 0)
        height = 16384 + (i if kind!='webp' else 0)
        inline(f'{kind}-oversized-{i:03}', kind,resized_header(kind,body,width,height))

# A full-color IHDR makes Go allocate 1 GiB if the limit is disabled, even
# though the deflate stream contains only one byte, not the declared raster.
inline('png-pixel-memory', 'png', png(16384,16384,8,6,zlib.compress(b'\0')))
assert len(rows) == len({row['name'] for row in rows})
Path(sys.argv[1]).write_text(json.dumps(rows, separators=(',', ':'))+'\n')
