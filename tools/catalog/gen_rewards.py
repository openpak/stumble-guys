#!/usr/bin/env python3
"""Generate the curated Stumble Guys Rewards catalogue import JSON and extract real per-item PNG
preview art from the Switch RomFS icon bundles (openpak/prds#141, openpak/prds#148).

Usage:
    python3 tools/catalog/gen_rewards.py \
        --shared cmd/stumbled/shared.json \
        --bundles <dir containing skinicons/footstepicons/animationicons/emoteicons .bundle files> \
        --out-import tools/catalog/stumble-rewards-import.json \
        --out-art <dir for 320x320 PNGs> \
        [--contact-sheet <path/to/sheet.png>]

Every curated item is purely cosmetic (no gameplay-affecting action emotes), exists in shared.json,
and has local Switch assets + real extracted PNG preview art.
"""
import argparse
import glob
import hashlib
import json
import os
import re
import sys

import UnityPy
from PIL import Image

GAME_ID = "stumble-guys"
PLATFORMS = ["switch"]
PRICES = {"common": 30, "rare": 80, "epic": 200, "legendary": 400}

# Curated pilot set: (game_ref, slot, display_name, rarity, origin, sprite_name)
# - Base items (origin="base", price=None): default starter kit every player owns.
# - Store items (origin="store"): purely cosmetic unlocks priced by rarity in Rewards points.
CURATED_ITEMS = [
    # --- Starter base set (8 items, price=null, not sold in shops) ---
    ("SKIN1", "skin", "Mr. Stumble", "common", "base", "skin1_icon"),
    ("footsteps_smoke", "footsteps", "Smoke Footsteps", "common", "base", "Steps001_Smoke_Icon"),
    ("animation1", "animation", "Victory", "common", "base", "Victory001_Victory_Icon"),
    ("emote_happy", "emote", "Happy Emote", "common", "base", "emote_happy"),
    ("emote_cry", "emote", "Cry Emote", "common", "base", "emote_cry"),
    ("emote_hi", "emote", "Hi Emote", "common", "base", "emote_hi"),
    ("emote_gg", "emote", "GG Emote", "common", "base", "emote_gg"),
    ("emote_haha", "emote", "Haha Emote", "common", "base", "emote_haha"),

    # --- Unlockable Skins (14 items) ---
    ("SKIN6", "skin", "Firefighter", "common", "store", "skin6_icon"),
    ("SKIN14", "skin", "Cowboy", "common", "store", "skin14_icon"),
    ("SKIN20", "skin", "Chef", "common", "store", "skin20_icon"),
    ("SKIN64", "skin", "Penguin", "common", "store", "skin64_icon"),
    ("SKIN11", "skin", "Viking", "rare", "store", "skin11_icon"),
    ("SKIN17", "skin", "Knight", "rare", "store", "skin17_icon"),
    ("SKIN22", "skin", "Pirate", "rare", "store", "skin22_icon"),
    ("SKIN49", "skin", "Chicken", "rare", "store", "skin49_icon"),
    ("SKIN71", "skin", "Red Panda", "rare", "store", "skin71_icon"),
    ("SKIN16", "skin", "Wizard", "epic", "store", "skin16_icon"),
    ("SKIN21", "skin", "Ninja", "epic", "store", "skin21_icon"),
    ("SKIN23", "skin", "Astronaut", "epic", "store", "skin23_icon"),
    ("SKIN57", "skin", "Robot", "epic", "store", "skin57_icon"),
    ("SKIN55", "skin", "Golden King", "legendary", "store", "skin55_icon"),
    ("SKIN69", "skin", "T-Rex", "legendary", "store", "skin69_icon"),

    # --- Unlockable Footsteps (5 items) ---
    ("footsteps_confetti", "footsteps", "Confetti Footsteps", "common", "store", "Steps003_Confetti_Icon"),
    ("footsteps_fire", "footsteps", "Fire Footsteps", "rare", "store", "Steps005_Fire_Icon"),
    ("footsteps_sparkles", "footsteps", "Sparkles Footsteps", "rare", "store", "Steps004_Sparkles_Icon"),
    ("footsteps_banana", "footsteps", "Banana Footsteps", "rare", "store", "Steps011_Banana_Icon"),
    ("footsteps_rainbow", "footsteps", "Rainbow Footsteps", "epic", "store", "Steps012_Rainbow_Icon"),

    # --- Unlockable Victory Animations (5 items) ---
    ("animation3", "animation", "Jumping Jack", "common", "store", "Victory003_JumpingJack_Icon"),
    ("animation8", "animation", "Breakdance", "rare", "store", "Victory008_DanceBreak_Icon"),
    ("animation11", "animation", "Dab Dance", "rare", "store", "Victory011_DanceDab_Icon"),
    ("animation10", "animation", "Backflip", "epic", "store", "Victory010_Backflip_Icon"),
    ("animation12", "animation", "Floor Spin", "epic", "store", "Victory012_FloorRunnerSpin_Icon"),

    # --- Unlockable Social Emotes (5 items; purely visual, no gameplay action emotes) ---
    ("emote_angry", "emote", "Angry Emote", "common", "store", "Emote003_Angry"),
    ("emote_cool", "emote", "Cool Emote", "common", "store", "Emote004_Cool"),
    ("emote_thumb", "emote", "Thumbs Up Emote", "common", "store", "Emote005_ThumbsUp"),
    ("emote_crown", "emote", "Crown Emote", "rare", "store", "Emote007_Crown"),
    ("emote_dab", "emote", "Dab Emote", "rare", "store", "Emote027_Dab"),
]


def game_item_id(game: str, slot: str, ref: str) -> str:
    """Matches rewards store.GameItemID exactly."""
    slug = re.sub(r"[^a-z0-9]+", "-", ref.lower()).strip("-")
    iid = f"{game}-{slot}-{slug}"
    if len(iid) > 63 or not slug:
        h = hashlib.sha1(f"{game}\x00{slot}\x00{ref}".encode()).hexdigest()[:8]
        iid = iid[:54].rstrip("-") + "-" + h
    return iid


def square_png(im: Image.Image, size: int = 320, pad: int = 24) -> Image.Image:
    im = im.convert("RGBA")
    bbox = im.getbbox()
    if bbox:
        im = im.crop(bbox)
    inner = size - 2 * pad
    scale = min(inner / im.width, inner / im.height)
    # Upscale small icons gently (capped at 2.2x to keep edges crisp) and downscale large ones cleanly.
    scale = min(scale, 2.2)
    nw, nh = max(1, round(im.width * scale)), max(1, round(im.height * scale))
    im = im.resize((nw, nh), Image.LANCZOS)
    canvas = Image.new("RGBA", (size, size), (0, 0, 0, 0))
    canvas.paste(im, ((size - nw) // 2, (size - nh) // 2), im)
    return canvas


def load_sprites(bundles_dir: str) -> dict:
    sprites = {}
    for path in sorted(glob.glob(os.path.join(bundles_dir, "*.bundle"))):
        env = UnityPy.load(path)
        for obj in env.objects:
            if obj.type.name == "Sprite":
                sp = obj.read()
                sprites[sp.m_Name.lower()] = (sp.m_Name, os.path.basename(path), sp.image)
    return sprites


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--shared", default="cmd/stumbled/shared.json")
    ap.add_argument("--bundles", required=True)
    ap.add_argument("--out-import", default="tools/catalog/stumble-rewards-import.json")
    ap.add_argument("--out-art", required=True)
    ap.add_argument("--contact-sheet", default="")
    ap.add_argument("--catalog-rev", default="switch-0.81.0.21-pilot1")
    args = ap.parse_args()

    shared = json.load(open(args.shared))
    valid_refs = {
        "skin": {x["SkinID"] for x in shared["Skins_v4"]},
        "footsteps": {x["ID"] for x in shared["Footsteps_v2"]},
        "animation": {x["ID"] for x in shared["Animations_v2"]},
        "emote": {x["ID"] for x in shared["Emotes_v2"]},
    }

    sprites = load_sprites(args.bundles)
    os.makedirs(args.out_art, exist_ok=True)

    import_items = []
    manifest = {}
    tiles = []

    for ref, slot, name, rarity, origin, sprite_name in CURATED_ITEMS:
        if ref not in valid_refs[slot]:
            sys.exit(f"ERROR: {slot}/{ref} not found in {args.shared}")
        sp = sprites.get(sprite_name.lower())
        if sp is None:
            sys.exit(f"ERROR: sprite {sprite_name!r} for {slot}/{ref} not found in {args.bundles}")
        real_sprite, bundle_name, img = sp
        iid = game_item_id(GAME_ID, slot, ref)
        sq = square_png(img, size=320, pad=16)
        out_png = os.path.join(args.out_art, f"{iid}.png")
        sq.save(out_png, optimize=True)
        tiles.append((iid, name, sq))

        row = {
            "game_ref": ref,
            "slot": slot,
            "name": name,
            "rarity": rarity,
            "origin": origin,
            "deliverable": True,
            "platforms": PLATFORMS,
        }
        if origin != "base":
            row["price"] = PRICES[rarity]
        import_items.append(row)
        manifest[iid] = {
            "game_ref": ref,
            "slot": slot,
            "name": name,
            "origin": origin,
            "price": row.get("price"),
            "bundle": bundle_name,
            "sprite": real_sprite,
            "png": out_png,
        }

    payload = {"catalog_rev": args.catalog_rev, "items": import_items}
    with open(args.out_import, "w") as f:
        json.dump(payload, f, indent=2)
        f.write("\n")

    with open(os.path.join(args.out_art, "manifest.json"), "w") as f:
        json.dump(manifest, f, indent=2)
        f.write("\n")

    if args.contact_sheet:
        cols = 8
        rows = (len(tiles) + cols - 1) // cols
        cell = 128
        sheet = Image.new("RGBA", (cols * cell, rows * cell), (32, 36, 44, 255))
        for idx, (_, _, im) in enumerate(tiles):
            thumb = im.resize((cell - 8, cell - 8), Image.LANCZOS)
            r, c = divmod(idx, cols)
            sheet.paste(thumb, (c * cell + 4, r * cell + 4), thumb)
        sheet.save(args.contact_sheet)

    base_n = sum(1 for x in import_items if x["origin"] == "base")
    store_n = sum(1 for x in import_items if x["origin"] == "store")
    print(f"generated {len(import_items)} items ({base_n} base, {store_n} store) -> {args.out_import}")


if __name__ == "__main__":
    main()
