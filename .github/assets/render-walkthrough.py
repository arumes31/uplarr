"""Render annotations over the repository's existing, unmodified UI capture."""
from pathlib import Path
from PIL import Image, ImageDraw, ImageFont

root = Path(__file__).parent
shot = Image.open(root / 'interface.png').convert('RGB')
width, height = (1200, 794)
shot = shot.resize((1200, 750), Image.Resampling.LANCZOS)
font = ImageFont.truetype('/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf', 20)
screens = [
    ('1. Browse your local folder', (148, 42, 659, 380), (234, 138)),
    ('2. Choose the remote destination', (663, 42, 1189, 382), (787, 166)),
    ('3. Watch the transfer queue', (9, 394, 1190, 527), (540, 494)),
    ('4. Review the connection and transfer log', (10, 543, 1190, 744), (694, 552)),
]
for theme, bg, fg, outline in [('light', '#edf5ff', '#132344', '#1d70b8'), ('dark', '#15243a', '#f4f8ff', '#5bc0ff')]:
    frames = []
    for label, region, tip in screens:
        frame = Image.new('RGB', (width, height), bg)
        frame.paste(shot, (0, 0))
        draw = ImageDraw.Draw(frame)
        draw.rounded_rectangle(region, radius=8, outline=outline, width=5)
        x, y = tip
        draw.polygon([(x,y),(x+18,y+28),(x+11,y+25),(x+8,y+34),(x+3,y+32),(x+6,y+23),(x,y+26)],
                     fill='#fff', outline='#091528', width=2)
        draw.text((20, 761), label + '  ·  annotated product screenshot', font=font, fill=fg)
        frames.append(frame)
    frames[0].save(root / f'walkthrough-{theme}.webp', save_all=True,
                   append_images=frames[1:], duration=3000, loop=0, quality=82, method=6)
