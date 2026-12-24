from pathlib import Path
from html import escape
import sys,json
P=Path(__file__).parent
name,pitch,a,b,icon,steps,features=json.loads((P/'design.json').read_text(encoding="utf-8"))
for mode in ('light','dark'):
 dark=mode=='dark'
 bg,ink,muted,card=('#0c1424','#f1f5ff','#b3c5d8','#172840') if dark else ('#f6f9fc','#102239','#39536a','#ffffff')
 esc=escape
 common=f'<style>text{{font-family:system-ui,-apple-system,Segoe UI,sans-serif}}.intro{{animation:entry .6s ease-out both}}.mark{{stroke-dasharray:240;animation:draw 1.5s ease-out both}}.glow{{animation:drift 8s ease-in-out infinite alternate}}.dash{{stroke-dasharray:7 9;animation:flow 8s linear infinite}}.pulse{{animation:pulse 8s ease-in-out infinite}}@keyframes entry{{from{{opacity:.25;transform:translateY(8px)}}to{{opacity:1;transform:translateY(0)}}}}@keyframes draw{{from{{stroke-dashoffset:240}}to{{stroke-dashoffset:0}}}}@keyframes drift{{to{{transform:translate(28px,-14px)}}}}@keyframes flow{{to{{stroke-dashoffset:-80}}}}@keyframes pulse{{50%{{opacity:.48}}}}@media(prefers-reduced-motion:reduce){{*{{animation:none!important}}}}</style>'
 def svg(w,h,title,body):return f'<svg xmlns="http://www.w3.org/2000/svg" width="{w}" height="{h}" viewBox="0 0 {w} {h}" role="img"><title>{esc(title)}</title>{common}{body}</svg>\n'
 def txt(x,y,s,size=21,fill=None,weight=500):return f'<text x="{x}" y="{y}" fill="{fill or ink}" font-size="{size}" font-weight="{weight}">{esc(s)}</text>'
 defs=f'<defs><pattern id="grid" width="22" height="22" patternUnits="userSpaceOnUse"><circle cx="2" cy="2" r="1.3" fill="{ink}" opacity=".06"/></pattern><filter id="blur"><feGaussianBlur stdDeviation="30"/></filter></defs>'
 ban=defs+f'<rect width="1280" height="320" rx="26" fill="{bg}"/><rect width="1280" height="320" rx="26" fill="url(#grid)"/><g class="glow" filter="url(#blur)" opacity=".34"><ellipse cx="1040" cy="68" rx="205" ry="80" fill="{a}"/><ellipse cx="1115" cy="251" rx="121" ry="45" fill="{b}"/></g><rect x="73" y="97" width="123" height="123" rx="25" fill="{card}" stroke="{a}" stroke-width="2"/><path class="mark" transform="translate(95 126)" d="{icon}" fill="none" stroke="{a if not dark else '#a7d6ff'}" stroke-width="4" stroke-linecap="round" stroke-linejoin="round"/><g class="intro">'+txt(235,143,name,56,weight=750)+txt(238,188,pitch,25,muted)+txt(239,231,'SELF-HOSTED',13,muted,720)+'</g>'
 (P/f'banner-{mode}.svg').write_text(svg(1280,320,name+' — '+pitch,ban), encoding="utf-8")
 feat=f'<rect width="960" height="220" rx="20" fill="{bg}"/>'
 for i,label in enumerate(features):
  x=24+(i%3)*309;y=24+(i//3)*92
  feat+=f'<rect x="{x}" y="{y}" width="292" height="75" rx="12" fill="{card}" stroke="{a}" stroke-opacity=".35"/><circle class="pulse" style="animation-delay:{i*.45:.2f}s" cx="{x+25}" cy="{y+37}" r="6" fill="{a}"/>'+txt(x+45,y+45,label,21)
 (P/f'features-{mode}.svg').write_text(svg(960,220,name+' features: '+', '.join(features),feat), encoding="utf-8")
 how=f'<rect width="960" height="126" rx="19" fill="{bg}"/>'
 for i,s in enumerate(steps):
  x=26+i*318
  how+=f'<rect x="{x}" y="29" width="271" height="65" rx="12" fill="{card}" stroke="{a}" stroke-opacity=".45"/>'+txt(x+17,68,str(i+1).zfill(2),15,muted,740)+txt(x+52,68,s,21)
  if i<2:how+=f'<path class="dash" d="M{x+274} 62h40" stroke="{a}" stroke-width="3"/>'
 (P/f'how-it-works-{mode}.svg').write_text(svg(960,126,name+' workflow: '+', '.join(steps),how), encoding="utf-8")
if '--social' in sys.argv:
 from PIL import Image,ImageDraw,ImageFont
 from pathlib import Path
 im=Image.new('RGB',(1280,640),'#101d30')
 draw=ImageDraw.Draw(im)
 def font(size,bold=False): return ImageFont.truetype('/usr/share/fonts/truetype/dejavu/DejaVuSans'+('-Bold' if bold else str())+'.ttf',size)
 for yy in range(0,640,25):
  for xx in range(0,1280,25):draw.ellipse((xx,yy,xx+2,yy+2),fill='#344559')
 draw.rounded_rectangle((62,102,1218,538),radius=34,fill='#172840',outline=a,width=3)
 draw.rectangle((101,171,122,429),fill=b)
 draw.text((163,198),name,fill='#f1f5ff',font=font(76,True))
 draw.text((169,315),pitch,fill='#b3c5d8',font=font(29))
 draw.text((171,420),'SELF-HOSTED',fill='#b3c5d8',font=font(17,True))
 im.save(P.parent/'social-preview.png',optimize=True)
