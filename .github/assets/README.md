# README artwork

The repository hosts its own light and dark SVGs. They contain no external resources and stop animating when the viewer requests reduced motion. The feature and workflow illustrations are explanatory diagrams, not live product captures.

Run `python3 .github/assets/render-readme-art.py` from the repository root to regenerate the SVGs. Add `--social` with Pillow and DejaVu Sans installed to regenerate `.github/social-preview.png`. GitHub repository administrators can upload that PNG as the social preview.

`interface.png` is the repository's original interface screenshot, copied without alteration. Run `python3 .github/assets/render-walkthrough.py` with Pillow and DejaVu Sans to generate the two annotated WebP walkthroughs. The README uses the unchanged screenshot for visitors who prefer reduced motion.
