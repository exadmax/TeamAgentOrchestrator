"""Run against the Vite development server with the built-in mock API."""
import os
import sys
from playwright.sync_api import sync_playwright, expect

with sync_playwright() as driver:
    browser = driver.chromium.launch(executable_path=os.environ.get("CHROMIUM", "/usr/bin/chromium"), headless=True, args=["--no-sandbox"])
    page = browser.new_page(viewport={"width": 1440, "height": 950})
    page.goto(sys.argv[1] if len(sys.argv) > 1 else "http://127.0.0.1:9245")
    page.locator(".tab").filter(has_text="Sprints").click()
    page.get_by_role("button", name="Run flow").click()
    expect(page.get_by_role("button", name="Stop flow")).to_be_visible()
    expect(page.get_by_text("merge approved cards", exact=True)).to_have_count(0)
    # Feed known backend-shaped snapshots through the mock's normal board event.
    page.evaluate("""async () => {
      const {mock} = await import('/src/mock.js');
      window.testMock = mock;
      await mock.call('UpdateTask', {id:'T001', title:'Card A', status:'review', branch:'tao/a',
        question:'Which scope applies?', reviewer:'revisor', block:{kind:'question',stage:'review',agent:'revisor'},
        handoffs:[{stage:'work',agent:'engenheiro',report:'12 tests passed'},{stage:'review',agent:'revisor',report:'Repair item two'}]});
      await mock.call('UpdateTask',{id:'T002',title:'Card B',status:'review',approved:true,branch:'tao/b'});
      await mock.call('UpdateTask',{id:'T004',title:'Dependent',status:'ready',deps:['T001']});
    }""")
    row = lambda task: page.locator("tr").filter(has_text=task)
    expect(row("Card A")).to_contain_text("Reply to QA Reviewer to resume review. Which scope applies?")
    expect(row("Card B")).to_contain_text("Approved. Open the card to merge.")
    expect(row("Dependent")).to_contain_text("Waiting for T001 to finish.")
    expect(row("Card B")).to_contain_text("Review", ignore_case=True)
    expect(row("Dependent")).to_contain_text("Ready", ignore_case=True)
    row("Card A").get_by_role("button").click()
    expect(page.get_by_text("12 tests passed", exact=True)).to_be_visible()
    expect(page.get_by_text("Repair item two", exact=True)).to_be_visible()
    page.get_by_role("button", name="Reply…").click()
    expect(page.get_by_text("QA Reviewer", exact=False).last).to_be_visible()
    page.locator("textarea:visible").last.fill("CSV only")
    page.get_by_role("button", name="OK", exact=True).last.click()
    expect(row("Card A")).to_contain_text("running", ignore_case=True)
    expect(row("Card A")).to_contain_text("Review", ignore_case=True, timeout=8000)
    row("Card A").get_by_role("button").click()
    expect(page.get_by_role("button", name="Merge", exact=True)).to_be_visible()
    state = page.evaluate("async () => (await testMock.call('Board')).tasks.find(t=>t.id==='T001')")
    assert state["status"] == "review" and state["approved"] and not state["question"]
    assert next(p for p in state["phases"] if p["phase"] == "merge")["status"] != "ok"
    print("PASS Chromium headless: flow control, two handoffs, reviewer reply, independent/dependent states, manual merge gate.")
    browser.close()
