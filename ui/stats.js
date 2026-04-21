const grid=document.getElementById('grid'),statusEl=document.getElementById('status'),
refreshBtn=document.getElementById('refresh-btn'),liveBtn=document.getElementById('live-btn'),
modalBg=document.getElementById('modal-bg'),modalName=document.getElementById('modal-name'),
chartArea=document.getElementById('chart-area'),rangeSel=document.getElementById('range-sel');
let liveTimer=null,chartInst=null,chartContainer=null,currentContainer=null;

function esc(s){return s.replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;')}

function cpuColor(milli){return milli>800?'crit':milli>400?'warn':'ok'}
function memCls(used,total){
	if(!total)return'ok';
	var pct=used/total*100;
	return pct>80?'crit':pct>60?'warn':'ok';
}

function fmtTime(u,vals){
	return vals.map(function(v){return new Date(v*1e3).toLocaleTimeString([],{"hour":"2-digit","minute":"2-digit"})});
}
function fmtCPU(u,vals){
	return vals.map(function(v){return v+'m'});
}
function fmtMem(u,vals){
	return vals.map(function(v){return v.toFixed(0)+' MB'});
}

function card(c){
	var mPct=c.mem_limit_mb?Math.min(c.mem_mb/c.mem_limit_mb*100,100):0;
	return '<div class="card">'+
'<div class="card-header"><span class="card-name">'+esc(c.name)+'</span><button class="chart-btn" onclick="openChart(\''+esc(c.name)+'\')">&#x1F4C8;</button></div>'+
'<div class="metric">'+
'<div class="metric-header"><span class="metric-label">CPU</span><span class="metric-value">'+c.cpu_milli+'m</span></div>'+
'<div class="bar-track"><div class="bar-fill '+cpuColor(c.cpu_milli)+'" style="width:'+Math.min(c.cpu_milli/10,100)+'%"></div></div>'+
'</div>'+
'<div class="metric">'+
'<div class="metric-header"><span class="metric-label">Memory</span><span class="metric-value">'+c.mem_mb.toFixed(1)+' / '+c.mem_limit_mb.toFixed(0)+' MB</span></div>'+
'<div class="bar-track"><div class="bar-fill '+memCls(c.mem_mb,c.mem_limit_mb)+'" style="width:'+mPct+'%"></div></div>'+
'</div>'+
'</div>';
}

async function load(){
	statusEl.textContent='Loading...';
	try{
		var r=await fetch('/api/stats');
		if(!r.ok)throw new Error('HTTP '+r.status);
		var data=await r.json();
		if(!data.length){grid.innerHTML='<div class="empty">No running containers</div>';statusEl.textContent='';return}
		data.sort(function(a,b){return a.name.localeCompare(b.name)});
		grid.innerHTML=data.map(card).join('');
		statusEl.textContent=new Date().toLocaleTimeString();
	}catch(e){grid.innerHTML='<div class="empty">'+esc(e.message)+'</div>';statusEl.textContent='Error'}
}

function openChart(name){
	currentContainer=name;
	modalName.textContent=name;
	modalBg.classList.add('open');
	loadChart();
}

function closeChart(){
	modalBg.classList.remove('open');
	if(chartInst){chartInst.destroy();chartInst=null}
	if(chartContainer&&chartContainer.parentNode)chartContainer.parentNode.removeChild(chartContainer);
	chartContainer=null;
}

async function loadChart(){
	if(chartInst){chartInst.destroy();chartInst=null}
	if(chartContainer&&chartContainer.parentNode)chartContainer.parentNode.removeChild(chartContainer);
	chartArea.innerHTML='<div class="chart-loading">Loading chart...</div>';

	try{
		var r=await fetch('/api/stats/history?container='+encodeURIComponent(currentContainer)+'&minutes='+rangeSel.value);
		if(!r.ok)throw new Error('HTTP '+r.status);
		var data=await r.json();
		if(!data.ts||!data.ts.length){chartArea.innerHTML='<div class="chart-loading">No history data yet</div>';return}
		renderChart(data);
	}catch(e){chartArea.innerHTML='<div class="chart-loading">Error: '+esc(e.message)+'</div>'}
}

function renderChart(data){
	chartArea.innerHTML='';
	chartContainer=document.createElement('div');
	chartContainer.className='chart-wrap';
	chartArea.appendChild(chartContainer);

	var opts={
		width:chartContainer.clientWidth,
		height:300,
		legend:{"show":false},
		scales:{"x":{},"y":{},"y2":{}},
		"axes":[
			{"stroke":"#484f58","grid":{"stroke":"#21262d"},"ticks":{"stroke":"#484f58"},"values":fmtTime},
			{"stroke":"#58a6ff","grid":{"show":false},"values":fmtCPU,"size":50},
			{"stroke":"#238636","grid":{"show":false},"side":3,"values":fmtMem,"size":60}
		],
		"series":[
			{},
			{"stroke":"#58a6ff","width":2,"label":"CPU","scale":"y"},
			{"stroke":"#238636","width":2,"label":"RAM","scale":"y2"}
		],
		"cursor":{"drag":{"x":true,"y":true}}
	};

	chartInst=new uPlot(opts,[data.ts,data.cpu,data.mem],chartContainer);
}

rangeSel.addEventListener('change',function(){
	loadChart();
});

document.getElementById('modal-close').addEventListener('click',closeChart);
modalBg.addEventListener('click',function(e){if(e.target===modalBg)closeChart()});

refreshBtn.addEventListener('click',load);
liveBtn.addEventListener('click',function(){
	if(liveTimer){
		clearInterval(liveTimer);liveTimer=null;
		liveBtn.textContent='Live';liveBtn.className='live';
	}else{
		load();
		liveTimer=setInterval(load,2000);
		liveBtn.textContent='Stop';liveBtn.className='stop';
	}
});

load();
