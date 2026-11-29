"""Generate the pinned image differential inputs (see TestPinnedOMPImageDifferential).

Usage: cases.py OUTPUT [--small]. With --small it leaves out every case whose generation or
decode allocates more than about 64 MiB (each row marked large): the at-limit images, which
Bun decodes in full, and the decode budget cases.
"""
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
OUTPUT = Path(next(arg for arg in sys.argv[1:] if not arg.startswith('--')))
SMALL = '--small' in sys.argv[1:]
FORMATS = dict(png='PNG', jpeg='JPEG', gif='GIF', webp='WEBP', bmp='BMP', tiff='TIFF', heic='HEIF', avif='AVIF')
PNG = b'\x89PNG\r\n\x1a\n'
U32BE = struct.Struct('>I')
U32LE = struct.Struct('<I')


def encode(kind, i):
    size = (16 + i % 13, 16 + i % 11)
    image = Image.new('RGB', size)
    image.putdata([((p*13+i)%256, (p*7+3*i)%256, (p*3+5*i)%256) for p in range(size[0]*size[1])])
    options = {}
    if kind == 'png' and i:
        # Each color type and bit depth Go decodes to a different image type.
        mode = ['RGB', 'RGBA', 'L', 'I;16', 'LA', 'P'][i % 6]
        image = image.convert('L').convert(mode) if mode == 'I;16' else image.convert(mode)
    if kind == 'jpeg' and i:
        # Progressive scans and 4:4:4, 4:2:2 and 4:2:0 chroma.
        options = dict(progressive=i % 2 == 0, subsampling=i % 3)
    buf = io.BytesIO()
    image.save(buf, format=FORMATS[kind], **options)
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


def zero_png(width, height, depth, color, row_bytes):
    # Feed zero rows through zlib one at a time, so no raster is ever held in memory.
    co = zlib.compressobj()
    row = bytes(1 + row_bytes)
    return png(width, height, depth, color, b''.join(co.compress(row) for _ in range(height)) + co.flush())


def gif_descriptor(body):
    first = 13 + (3 << ((body[10] & 7) + 1) if body[10] & 128 else 0)
    assert body[first] == 0x2c
    return first


def jpeg_frame(body):
    return min(at for at in (body.find(b'\xff\xc0'), body.find(b'\xff\xc2')) if at >= 0)


def webp(width, height, extended=False, payload=b''):
    vp8l = b'\x2f' + U32LE.pack((width-1) | ((height-1)<<14)) + payload
    chunks = b'VP8L' + U32LE.pack(len(vp8l)) + vp8l + b'\0' * (len(vp8l) % 2)
    if extended:
        chunks = b'VP8X' + U32LE.pack(10) + bytes(4) + (width-1).to_bytes(3, 'little') + (height-1).to_bytes(3, 'little') + chunks
    return b'RIFF'+U32LE.pack(4+len(chunks))+b'WEBP'+chunks


def plain_text_skew_gif(screen, frame, interlaced=False):
    # A plain-text extension whose first sub-block is 2 bytes, not 12: the pin's walk reaches a
    # 1x1 frame, Go's walk a frame x frame one (TestGIFWalksGoReadsApartAreNotDecoded).
    body = b'GIF89a' + struct.pack('<HH', screen, screen) + b'\x80\0\0' + b'\0\0\0\xff\xff\xff'
    body += b'\x21\x01\x02\0\0\x00'
    body += b'\x2c\0\0\0\0\x01\0\x01\0\x04\x02\x02\x44\x01\x00'
    return body + b'\x2c\0\0\0\0' + struct.pack('<HH', frame, frame) + (b'\x40' if interlaced else b'\0') + b'\x02\x00\x3b'


def resized_header(kind, body, width, height):
    if kind == 'png':
        return png(width, height, 1, 0, zlib.compress(b'\0'))
    if kind == 'jpeg':
        sof = jpeg_frame(body)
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


def bare_header(kind, body):
    # The body cut just after its full header, which carries the image's size.
    if kind == 'png':
        return body[:8+8+13+4]  # Through IHDR.
    if kind == 'jpeg':
        sof = jpeg_frame(body)  # Through the frame header.
        return body[:sof+2+int.from_bytes(body[sof+2:sof+4], 'big')]
    if kind == 'gif':
        return body[:13]  # Through the logical screen descriptor.
    if kind == 'webp':
        return body[:30]  # Through the first chunk's frame header.
    if kind == 'bmp':
        return body[:54]  # Through the DIB header.
    if kind == 'tiff':
        return body[:10+12*int.from_bytes(body[8:10], 'little')+4]  # Through the first IFD.
    return body[:body.index(b'mdat')+4]  # Through the meta box, to the coded data.


rows = []

def inline(name, kind, body=None, *, data=None, damaged=False, declared=None, large=False):
    if large and SMALL:
        return
    rows.append(dict(name=name, format=kind, mime='image/'+(declared or kind), data=base64.b64encode(body).decode() if body is not None else data, damaged=damaged, large=large))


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
    # Bun decodes an image at the limit in full, so every case at the limit is large.
    large = tag == 'at'
    if tag == 'at':
        if not SMALL:
            # A 1-bit raster at the limit. Feed zeroes through zlib in fixed-size blocks.
            size = n * ((n+7)//8 + 1)
            co = zlib.compressobj()
            compressed = b''.join(co.compress(bytes(m)) for m in [65536]*(size//65536)+[size%65536])+co.flush()
            inline('png-pixels-at', 'png', png(n,n,1,0,compressed), large=True)
    else:
        inline('png-pixels-over', 'png', resized_header('png',valid['png'],n,n))
    inline(f'jpeg-pixels-{tag}', 'jpeg', resized_header('jpeg',jpeg,n,n), damaged=tag=='at', large=large)
    inline(f'gif-pixels-{tag}', 'gif', resized_header('gif',gif,n,n), damaged=tag=='at', large=large)
    # Go's PNG decoder rejects this IDAT before it allocates the declared image.
    inline(f'png-pixels-bad-zlib-{tag}', 'png', png(n,n,8,6,b'\0\0'), damaged=True, large=large)
    inline(f'gif-canvas-{tag}', 'gif', gif[:6]+struct.pack('<HH',n,n)+gif[10:], large=large)
    inline(f'gif-no-code-size-{tag}', 'gif', resized_header('gif',gif,n,n)[:-1], damaged=tag=='at', large=large)
    inline(f'webp-lossless-pixels-{tag}', 'webp', webp(n,n), damaged=tag=='at', large=large)
    inline(f'webp-extended-pixels-{tag}', 'webp', webp(n,n,True), damaged=tag=='at', large=large)
    mismatch = webp(n,n,True)[:30]+valid['webp'][12:]
    mismatch = mismatch[:4]+U32LE.pack(len(mismatch)-8)+mismatch[8:]
    inline(f'webp-extended-mismatched-{tag}', 'webp', mismatch, large=large)
    for sign in [1,-1]:
        inline(f'bmp-pixels-{tag}'+('-top-down' if sign<0 else ''), 'bmp', resized_header('bmp',bmp,n,n*sign), large=large)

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
# Go's walk of the plain-text extension reaches a 1000x1000 frame the pin's walk never sees.
inline('gif-plain-text-skew','gif',plain_text_skew_gif(65535, 1000), damaged=True)

# Each image case the reviewer's round-11 and round-12 texts name (review 6099912958, its inline
# comments 4728642556 to 4728643120, and review 6100840082 with its comments from 4729511914).
tiny_tiff = io.BytesIO()
Image.new('RGB', (1, 1)).save(tiny_tiff, 'TIFF')
inline('review-r11-tiff-1x1', 'tiff', tiny_tiff.getvalue())
inline('review-r11-tiff-1x1-as-png', 'tiff', tiny_tiff.getvalue(), declared='png')
inline('review-r11-avif-ftyp', 'avif', b'\0\0\0\x14ftypavif\0\0\0\0mif1')
inline('review-r11-heic-ftyp-as-png', 'heic', b'\0\0\0\x14ftypheic\0\0\0\0mif1', declared='png')
# A valid PNG of 16384x16384 gray pixels, about 300 KB: zero rows streamed through zlib.
inline('review-r11-png-16384', 'png', zero_png(16384, 16384, 8, 0, 16384))
inline('review-r11-bm-junk-as-png', 'junk', b'BMW is a car brand', declared='png')
inline('review-r11-png-middle-cut', 'png', prefix+chunk(b'IDAT',data[:5]+data[len(data)//2:])+trailer, damaged=True)
inline('review-r11-png-bad-crc', 'png', raw_png[:end]+bytes([raw_png[end]^1])+raw_png[end+1:], damaged=True)
inline('review-r11-png-bad-adler', 'png', prefix+chunk(b'IDAT',data[:-1]+bytes([data[-1]^1]))+trailer, damaged=True)
inline('review-r11-png-missing-iend', 'png', raw_png[:-12], damaged=True)
inline('review-r11-jpeg-damaged-scan-with-eoi', 'jpeg', jpeg[:jpeg.index(b'\xff\xda')+14]+jpeg[-2:], damaged=True)
inline('review-r11-png-declared-gif', 'png', raw_png, declared='gif')
inline('review-r11-base64-cr', 'base64', data=base64.b64encode(raw_png).decode()[:8]+'\r'+base64.b64encode(raw_png).decode()[8:], declared='png')
inline('review-r11-base64-lf', 'base64', data=base64.b64encode(raw_png).decode()[:8]+'\n'+base64.b64encode(raw_png).decode()[8:], declared='png')
inline('review-r11-base64-unpadded', 'base64', data=base64.b64encode(raw_png).decode().rstrip('='), declared='png')
# Finding 1's GIF: a 65535x65535 screen and a 4000x4000 frame B, which Bun may decode in full.
inline('review-r12-gif-plain-text-skew', 'gif', plain_text_skew_gif(65535, 4000), damaged=True, large=True)
# The risks of review 6100840082: a 16-bit RGBA PNG and a progressive JPEG that declare 16383x16383,
# headers only, which Bun may try to decode in full.
inline('review-r12-png-16bit-rgba-at-limit', 'png', png(16383, 16383, 16, 6, b'\0\0'), damaged=True, large=True)
frame = b'\x08' + struct.pack('>HH', 16383, 16383) + b'\x03\x01\x11\x00\x02\x11\x00\x03\x11\x00'
jfif = b'\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00'
inline('review-r12-jpeg-progressive-at-limit', 'jpeg', jfif + b'\xff\xc2' + struct.pack('>H', len(frame)+2) + frame + b'\xff\xd9', damaged=True, large=True)

# The same decodable bytes in padded and unpadded forms, with a nonzero pad count.
raw_png += b'\0' if len(raw_png)%3 == 0 else b''
padded = base64.b64encode(raw_png).decode()
raw = padded.rstrip('=')
alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/'
for name,payload in dict(padded=padded, unpadded=raw, cr=padded[:8]+'\r'+padded[8:], lf=padded[:8]+'\n'+padded[8:], crlf=padded[:8]+'\r\n'+padded[8:], trailing_lf=padded+'\n', trailing_bits=raw[:-1]+alphabet[alphabet.index(raw[-1])+1]+padded[len(raw):], short_padding=raw+'=' if padded.endswith('==') else raw+'==', excess_padding=padded+'=', empty='', single='A', padding_only='==', url_alphabet='-w').items():
    inline('base64-'+name,'base64',data=payload,declared='png')
for name,value in dict(bad_percent_digits='DaTa:image/png,%GG', bad_percent_first='data:image/png,%x1', short_percent='data:image/png,%7', percent_in_base64='data:image/png;base64,%89', empty='data:image/png;base64,', no_comma='data:image/png%GG', external='https://example.invalid/image.png', percent_png='data:image/png,'+''.join(f'%{b:02X}' for b in valid['png']), percent_junk_plus='data:image/png,%70+lum', no_mime='data:;base64,'+padded, uppercase='DATA:ImAgE/PnG;BASE64,'+raw, mime_parameter='data:image/png;charset=utf-8;base64,'+padded).items():
    rows.append(dict(name='uri-'+name, format='uri', uri=value))

# Keep generated rasters small. The 130 oversized cases per format change only
# headers, so the fixtures themselves never contain a large raster.
for kind in FORMATS:
    for i in range(130):
        body = encode(kind, i+1)
        inline(f'{kind}-intact-{i:03}',kind,body)
        if kind == 'webp':
            # Keep the RIFF tag but damage the codec tag. A byte-only corruption
            # with a valid codec header is also covered by the at-limit cases.
            broken = body[:12]+b'FAIL'+body[16:]
        else:
            broken = body[:len(body)//2]+body[-2:]
        inline(f'{kind}-damaged-{i:03}',kind,broken,damaged=True)
        inline(f'{kind}-bare-{i:03}',kind,bare_header(kind,body),damaged=True)
        if kind == 'webp':
            # VP8L holds at most 16384 a side: past the limit by width, by height or both,
            # plain and extended, each with its own payload bytes.
            width, height = [(16384,16383), (16383,16384), (16384,16384)][i % 3]
            oversized = webp(width, height, extended=i % 2 == 1, payload=i.to_bytes(2, 'big'))
        else:
            oversized = resized_header(kind,body,16384+i,16384+i)
        inline(f'{kind}-oversized-{i:03}', kind, oversized)

# A full-color IHDR makes Go allocate 1 GiB if the limit is disabled, even
# though the deflate stream contains only one byte, not the declared raster.
inline('png-pixel-memory', 'png', png(16384,16384,8,6,zlib.compress(b'\0')))

# The decode budget of 256 MiB (R5): images within the pixel limit whose decode Go would
# allocate past it, by their headers, and one just under it, which the reader decodes.
if not SMALL:
    inline('png-budget-16bit-rgba', 'png', zero_png(6000, 6000, 16, 6, 6000*8), large=True)
    progressive = io.BytesIO()
    Image.new('RGB', (4500, 4500), (90, 140, 200)).save(progressive, 'JPEG', progressive=True, subsampling=0, quality=90)
    inline('jpeg-budget-progressive', 'jpeg', progressive.getvalue(), large=True)
    # 8000x8351 RGBA: 267,232,000 image bytes, rows and decoder state put it just under 256 MiB.
    inline('png-budget-just-under', 'png', zero_png(8000, 8351, 8, 6, 8000*4), large=True)
    inline('gif-budget-plain-text-frame', 'gif', plain_text_skew_gif(12000, 12000, interlaced=True), damaged=True, large=True)
assert len(rows) == len({row['name'] for row in rows})
OUTPUT.write_text(json.dumps(rows, separators=(',', ':'))+'\n')
